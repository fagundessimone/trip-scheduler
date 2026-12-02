package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"trip-scheduler/internal/store"
)

func TestExportSeedReference(t *testing.T) {
	pool, provider := openSchemaTestDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	applied, err := provider.Up(ctx)
	checkMigrations(t, applied, err, schemaVersion, seedVersion)
	reference, err := store.LoadReferenceData(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	server := newSyncServer(pool, reference, fixtureRest)
	defer server.Close()
	first := requireFixedExport(t, ctx, server, "GAR01", "2026-12-01")
	second := requireFixedExport(t, ctx, server, "GAR01", "2026-12-02")
	const referenceID = "V20261201001"
	if !slices.Contains(exportIDs(first), referenceID) || slices.Contains(exportIDs(second), referenceID) {
		t.Fatalf("reference trip assigned to the wrong day: %v / %v", exportIDs(first), exportIDs(second))
	}
	detail := first[1+slices.Index(exportIDs(first), referenceID)]
	if detail[31:55] != "202612012000202612021100" || detail[55:70] != "00000000      P" {
		t.Fatalf("unexpected reference record: %q", detail)
	}
}

func TestExportSchedulePostgreSQL(t *testing.T) {
	pool, provider := openSchemaTestDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	applied, err := provider.UpTo(ctx, schemaVersion)
	checkMigrations(t, applied, err, schemaVersion)
	fixture := insertSchemaFixtures(t, pool)
	reference, err := store.LoadReferenceData(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	server := newSyncServer(pool, reference, fixtureRest)
	defer server.Close()
	garage := fixture.garages[0]
	day := time.Date(2026, time.December, 4, 18, 0, 59, 0, time.UTC)

	t.Run("equivalence with JSON and stable ordering", func(t *testing.T) {
		insertDatedTrip(t, ctx, pool, garage, 2000, "ORDER-Z", "GYN", "CBA", day, "cancelled")
		id := insertDatedTrip(t, ctx, pool, garage, 2001, "EARLY", "CBA", "GYN", day.Add(-time.Hour), "scheduled")
		insertDatedTrip(t, ctx, pool, garage, 2002, "ORDER-A", "CBA", "GYN", day, "scheduled")
		insertDatedTrip(t, ctx, pool, fixture.garages[1], 2003, "OTHERGARAGE", "GYN", "CBA", day, "scheduled")
		pair := insertAllocationPair(t, ctx, pool, garage, 2001)
		requireAllocation(t, ctx, server, id, pair.registration, pair.prefix, 200, "")

		daily, _ := requireDailySchedule(t, ctx, server, "GAR01", "2026-12-04")
		records := requireFixedExport(t, ctx, server, "GAR01", "2026-12-04")
		if got := exportIDs(records); !slices.Equal(got, []string{"EARLY", "ORDER-A", "ORDER-Z"}) ||
			!slices.Equal(got, scheduleIDs(daily)) {
			t.Fatalf("JSON versus export mismatch: %v / %v", scheduleIDs(daily), got)
		}
		toDigits := strings.NewReplacer("-", "", "T", "", ":", "")
		for i, entry := range daily.Trips {
			detail := records[i+1]
			if detail[1:7] != fmt.Sprintf("%06d", i+1) || detail[25:28] != entry.Origin || detail[28:31] != entry.Destination ||
				detail[31:43] != toDigits.Replace(entry.Departure[:16]) ||
				detail[43:55] != toDigits.Replace(entry.Arrival[:16]) || detail[69:70] != entry.Situation {
				t.Fatalf("different details at index %d: %+v / %q", i, entry, detail)
			}
			registration, prefix := "00000000", "      "
			if entry.Allocation != nil {
				registration = fmt.Sprintf("%08d", entry.Allocation.DriverRegistration)
				prefix = fmt.Sprintf("%-6s", entry.Allocation.VehiclePrefix)
			}
			if detail[55:63] != registration || detail[63:69] != prefix {
				t.Fatalf("allocation differs at index %d: %+v / %q", i, entry, detail)
			}
		}
		assertExportTotals(t, records, "9000003000001000001")
		t.Logf("HTTP 200, %d bytes (spaces shown as middle dots):\n%s", 81*len(records), strings.ReplaceAll(strings.Join(records, "\n"), " ", "·"))
	})

	t.Run("empty file and errors without partial content", func(t *testing.T) {
		empty := requireFixedExport(t, ctx, server, "GAR01", "2026-12-25")
		assertExportTotals(t, empty, "9000000000000000000")
		if len(empty) != 2 {
			t.Fatalf("empty file has %d records, want 2", len(empty))
		}

		insertDatedTrip(t, ctx, pool, garage, 2010, "VALIDFIRST", "CBA", "GYN", day.AddDate(0, 0, 1), "scheduled")
		bad := newTripFixture(2011, garage, fixtureRest, func(item *tripFixture) {
			item.departure = day.AddDate(0, 0, 1).Add(time.Hour)
			item.arrival = time.Date(10000, time.January, 1, 15, 0, 0, 0, time.UTC)
		})
		insertedID(t, bad.insert(ctx, pool))
		assertExportError(t, ctx, server, "2026-12-05", 500, "internal_error")

		closed, err := pgxpool.NewWithConfig(ctx, pool.Config())
		if err != nil {
			t.Fatal(err)
		}
		closed.Close()
		unavailable := newSyncServer(closed, reference, fixtureRest)
		defer unavailable.Close()
		assertExportError(t, ctx, unavailable, "2026-12-04", 503, "database_unavailable")
	})

	t.Run("sync allocate cancel and reschedule", func(t *testing.T) {
		before := requireSyncBatch(t, ctx, server, scheduleSyncEvent("EXPFLOW", "2026-12-07T12:00:00Z", "2026-12-08"))
		requireSyncResults(t, before, "applied")
		id := *before.Results[0].TripID
		pair := insertAllocationPair(t, ctx, pool, garage, 2020)

		check := func(date, fields, trailer string) {
			t.Helper()
			records := requireFixedExport(t, ctx, server, "GAR01", date)
			if len(records) != 3 || records[1][55:70] != fields {
				t.Fatalf("unexpected flow records: %q", records)
			}
			assertExportTotals(t, records, trailer)
		}
		check("2026-12-08", "00000000      P", "9000001000000000001")
		requireAllocation(t, ctx, server, id, pair.registration, pair.prefix, 200, "")
		check("2026-12-08", fmt.Sprintf("%08s%-6sA", pair.registration, pair.prefix), "9000001000000000000")
		requireCancellation(t, postCancel(ctx, server, id), id, 200, "")
		check("2026-12-08", "00000000      C", "9000001000001000000")

		updated := requireSyncBatch(t, ctx, server, scheduleSyncEvent("EXPFLOW", "2026-12-07T13:00:00Z", "2026-12-09"))
		requireSyncResults(t, updated, "applied")
		assertSyncID(t, updated.Results[0], id)
		old := requireFixedExport(t, ctx, server, "GAR01", "2026-12-08")
		if len(old) != 2 {
			t.Fatalf("rescheduled trip still exported on the old day: %q", old)
		}
		check("2026-12-09", "00000000      P", "9000001000000000001")
	})
}

func getExport(ctx context.Context, server *httptest.Server, garage, date string) (int, http.Header, []byte, error) {
	url := fmt.Sprintf("%s/garages/%s/export?date=%s", server.URL, garage, date)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	response, err := server.Client().Do(request)
	if err != nil {
		return 0, nil, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, response.Header, body, err
}

func requireFixedExport(t *testing.T, ctx context.Context, server *httptest.Server, garage, date string) []string {
	t.Helper()
	status, header, body, err := getExport(ctx, server, garage, date)
	if status != 200 || err != nil || header.Get("Content-Type") != "text/plain; charset=us-ascii" ||
		header.Get("Content-Disposition") != fmt.Sprintf("attachment; filename=%q", garage+"_"+strings.ReplaceAll(date, "-", "")+".txt") ||
		header.Get("Content-Length") != strconv.Itoa(len(body)) {
		t.Fatalf("export got HTTP %d %+v %q, error=%v", status, header, body, err)
	}
	if len(body) < 162 || len(body)%81 != 0 || body[len(body)-1] != '\n' {
		t.Fatalf("invalid file framing: %q", body)
	}
	lines := strings.Split(string(body[:len(body)-1]), "\n")
	for i, line := range lines {
		kind := byte('2')
		switch i {
		case 0:
			kind = '1'
		case len(lines) - 1:
			kind = '9'
		}
		if len(line) != 80 || line[0] != kind {
			t.Fatalf("invalid record %d: %q", i, line)
		}
		for j := 0; j < len(line); j++ {
			if line[j] < 0x20 || line[j] > 0x7e {
				t.Fatalf("non-printable ASCII in record %d at byte %d: %q", i, j, line)
			}
		}
	}
	return lines
}

func assertExportError(t *testing.T, ctx context.Context, server *httptest.Server, date string, wantStatus int, wantCode string) {
	t.Helper()
	status, header, body, err := getExport(ctx, server, "GAR01", date)
	var got struct{ Error string }
	decodeErr := json.Unmarshal(body, &got)
	if err != nil || decodeErr != nil || status != wantStatus || got.Error != wantCode ||
		header.Get("Content-Type") != "application/json" || header.Get("Content-Disposition") != "" || bytes.HasPrefix(body, []byte("1GAR01")) {
		t.Fatalf("export error got HTTP %d %+v %q, errors=%v %v", status, header, body, err, decodeErr)
	}
}

func exportIDs(records []string) []string {
	ids := make([]string, 0, len(records)-2)
	for _, detail := range records[1 : len(records)-1] {
		ids = append(ids, strings.TrimRight(detail[7:19], " "))
	}
	return ids
}

func assertExportTotals(t *testing.T, records []string, want string) {
	t.Helper()
	if record := records[len(records)-1]; record != want+strings.Repeat(" ", 61) {
		t.Fatalf("unexpected trailer %q, want %q and 61 spaces", record, want)
	}
}
