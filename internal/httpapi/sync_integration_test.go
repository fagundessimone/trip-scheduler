package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"trip-scheduler/internal/httpapi"
	"trip-scheduler/internal/store"
)

const originalVersion = "2026-11-30T14:05:00Z"

func TestSyncTripsPostgreSQL(t *testing.T) {
	pool, provider := openSchemaTestDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	applied, err := provider.Up(ctx)
	checkMigrations(t, applied, err, schemaVersion, seedVersion)
	cleanUpSyncedFixtures(t, ctx, pool)
	reference, err := store.LoadReferenceData(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	garage, _ := reference.Garage("GAR01")

	server := newSyncServer(pool, reference, fixtureRest)
	defer server.Close()

	t.Run("reference seed and insert through HTTP", func(t *testing.T) {
		response := requireSyncBatch(t, ctx, server, syncEvent("V20261201001", originalVersion, nil), syncEvent("SYNCREF", originalVersion, nil))
		requireSyncResults(t, response, "ignored_stale", "applied")
		id, saved := readSyncTrip(t, ctx, pool, "SYNCREF")
		seedID, seeded := readSyncTrip(t, ctx, pool, "V20261201001")
		assertSyncID(t, response.Results[1], id)
		utc := time.Date(2026, time.December, 2, 0, 0, 0, 0, time.UTC)
		for _, record := range []tripFixture{saved, seeded} {
			if record.garage != garage.ID || record.line != "L1020" || record.origin != "CBA" ||
				record.destination != "GYN" || record.status != "scheduled" || record.driver != nil || record.vehicle != nil ||
				!record.departure.Equal(utc) || !record.arrival.Equal(utc.Add(14*time.Hour)) ||
				!record.restUntil.Equal(utc.Add(22*time.Hour)) ||
				!record.sourceUpdatedAt.Equal(time.Date(2026, time.November, 30, 14, 5, 0, 0, time.UTC)) {
				t.Fatalf("unexpected reference trip: %+v", record)
			}
		}
		if seedID == id {
			t.Fatal("seed and new trip must have distinct IDs")
		}
		requireSyncResults(t, requireSyncBatch(t, ctx, server, syncEvent("SYNCREF", originalVersion, nil)), "ignored_stale")
		assertSyncStored(t, ctx, pool, id, "SYNCREF", "L1020", "scheduled")
	})

	t.Run("version order and microsecond precision", func(t *testing.T) {
		fractional := newSyncServer(pool, reference, 5*time.Hour+30*time.Minute)
		defer fractional.Close()
		first := requireSyncBatch(t, ctx, fractional, syncEvent("SYNCORDER", "2026-11-30T11:05:00.123456789-03:00", nil))
		requireSyncResults(t, first, "applied")
		id, saved := readSyncTrip(t, ctx, pool, "SYNCORDER")
		assertSyncID(t, first.Results[0], id)
		wantVersion := time.Date(2026, time.November, 30, 14, 5, 0, 123456000, time.UTC)
		if !saved.sourceUpdatedAt.Equal(wantVersion) || saved.restUntil.Sub(saved.arrival) != 5*time.Hour+30*time.Minute {
			t.Fatalf("unexpected version or rest: %+v", saved)
		}
		modifyLine := func(event map[string]string) { event["line_code"] = "LNEW" }
		requireSyncResults(t, requireSyncBatch(t, ctx, fractional,
			syncEvent("SYNCORDER", originalVersion, modifyLine),
			syncEvent("SYNCORDER", "2026-11-30T14:05:00.123456999Z", modifyLine)), "ignored_stale", "ignored_stale")
		assertSyncStored(t, ctx, pool, id, "SYNCORDER", "L1020", "scheduled")
		newer := requireSyncBatch(t, ctx, fractional, syncEvent("SYNCORDER", "2026-11-30T14:05:00.123457Z", modifyLine))
		requireSyncResults(t, newer, "applied")
		assertSyncID(t, newer.Results[0], id)
		assertSyncStored(t, ctx, pool, id, "SYNCORDER", "LNEW", "scheduled")
	})

	t.Run("partial validation and persistence failures", func(t *testing.T) {
		if _, err := pool.Exec(ctx, "ALTER TABLE trips ADD CONSTRAINT test_sync_failure CHECK (external_id <> 'SQLFAIL')"); err != nil {
			t.Fatal(err)
		}
		response := requireSyncBatch(t, ctx, server,
			syncEvent("GOOD1", originalVersion, nil),
			syncEvent("BAD1", originalVersion, func(event map[string]string) { event["origin"] = "XXX" }),
			42,
			syncEvent("BAD2", originalVersion, func(event map[string]string) { event["departure"] = "wrong" }),
			syncEvent("SQLFAIL", originalVersion, nil),
			syncEvent("GOOD2", originalVersion, nil))
		requireSyncResults(t, response, "applied", "failed", "failed", "failed", "failed", "applied")
		if response.Results[1].Error != "terminal de origem desconhecido: XXX" ||
			response.Results[2].ExternalID != "" || response.Results[2].Error != "estrutura da viagem inválida" ||
			!strings.Contains(response.Results[3].Error, "departure") || response.Results[4].Error != "falha ao persistir viagem" {
			t.Fatalf("unexpected partial errors: %+v", response)
		}
		for index, externalID := range map[int]string{0: "GOOD1", 5: "GOOD2"} {
			id, _ := readSyncTrip(t, ctx, pool, externalID)
			assertSyncID(t, response.Results[index], id)
		}
	})

	t.Run("preservation cancellation and reactivation", func(t *testing.T) {
		id, original := insertSyncAllocation(t, ctx, pool, garage.ID, "SYNCALLOC", 101)
		staleCancel := func(event map[string]string) { event["status"] = "cancelled" }
		requireSyncResults(t, requireSyncBatch(t, ctx, server,
			syncEvent("SYNCALLOC", "2026-11-29T00:00:00Z", staleCancel)), "ignored_stale")
		stillOriginal := assertStoredAllocation(t, ctx, pool, "SYNCALLOC", original)
		if !stillOriginal.departure.Equal(original.departure) || !stillOriginal.arrival.Equal(original.arrival) ||
			!stillOriginal.sourceUpdatedAt.Equal(original.sourceUpdatedAt) {
			t.Fatalf("stale event changed the stored version: %+v", stillOriginal)
		}

		preserved := requireSyncBatch(t, ctx, server, syncEvent("SYNCALLOC", originalVersion, func(event map[string]string) {
			event["garage_code"] = "GAR02"
		}))
		requireSyncResults(t, preserved, "applied")
		assertSyncID(t, preserved.Results[0], id)
		updated := assertStoredAllocation(t, ctx, pool, "SYNCALLOC", original)
		garageTwo, _ := reference.Garage("GAR02")
		if updated.garage != garageTwo.ID || preserved.Results[0].AllocationRemoved {
			t.Fatalf("unexpected result after moving garage: %+v, %+v", updated, preserved)
		}
		requireSyncResults(t, requireSyncBatch(t, ctx, server,
			syncEvent("SYNCALLOC", originalVersion, staleCancel)), "ignored_stale")
		assertStoredAllocation(t, ctx, pool, "SYNCALLOC", updated)
		cancelled := requireSyncBatch(t, ctx, server, syncEvent("SYNCALLOC", "2026-11-30T14:06:00Z", staleCancel))
		requireSyncResults(t, cancelled, "applied")
		assertSyncID(t, cancelled.Results[0], id)
		assertSyncUnallocated(t, ctx, pool, id, "SYNCALLOC", "cancelled")
		requireSyncResults(t, requireSyncBatch(t, ctx, server,
			syncEvent("SYNCALLOC", "2026-11-30T14:07:00Z", nil)), "applied")
		assertSyncUnallocated(t, ctx, pool, id, "SYNCALLOC", "scheduled")
	})

	for _, shared := range []string{"driver", "vehicle"} {
		t.Run("releases allocation on "+shared+" conflict", func(t *testing.T) {
			number := uint16(201)
			if shared == "vehicle" {
				number = 301
			}
			externalID := "CLASH" + shared
			id, original := insertSyncAllocation(t, ctx, pool, garage.ID, externalID, number)
			insertSyncBlocker(t, ctx, pool, garage.ID, original, shared, number+1)
			response := requireSyncBatch(t, ctx, server, syncEvent(externalID, originalVersion, conflictingSyncTimes))
			requireSyncResults(t, response, "applied")
			assertSyncID(t, response.Results[0], id)
			if !response.Results[0].AllocationRemoved {
				t.Fatalf("missing allocation_removed: %+v", response)
			}
			assertSyncUnallocated(t, ctx, pool, id, externalID, "scheduled")
			_, saved := readSyncTrip(t, ctx, pool, externalID)
			if !saved.departure.Equal(time.Date(2026, time.December, 2, 7, 0, 0, 0, time.UTC)) {
				t.Fatalf("reschedule did not persist: %+v", saved)
			}
		})
	}

	t.Run("concurrent versions", func(t *testing.T) { testConcurrentSyncVersions(t, ctx, pool, server) })
	t.Run("fallback races", func(t *testing.T) { testSyncFallback(t, ctx, pool, server, reference, garage.ID) })

	t.Run("database unavailable", func(t *testing.T) {
		closed, err := pgxpool.NewWithConfig(ctx, pool.Config())
		if err != nil {
			t.Fatal(err)
		}
		closed.Close()
		outage := newSyncServer(closed, reference, fixtureRest)
		defer outage.Close()
		status, body, err := postSync(ctx, outage, syncEvent("OUTAGE", originalVersion, nil))
		if err != nil || status != http.StatusServiceUnavailable || !bytes.Contains(body, []byte("DATABASE_UNAVAILABLE")) {
			t.Fatalf("outage got HTTP %d %s, err=%v", status, body, err)
		}
	})
}

func cleanUpSyncedFixtures(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	var lastTrip, lastVehicle, lastDriver int64
	err := pool.QueryRow(ctx, `SELECT (SELECT max(id) FROM trips), (SELECT max(id) FROM vehicles),
		(SELECT max(id) FROM drivers)`).Scan(&lastTrip, &lastVehicle, &lastDriver)
	if err != nil {
		t.Fatal(err)
	}
	// Remove fixtures created after the seed so its Down can release
	// referenced terminals and garages in this disposable schema.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, cleanup := range []struct {
			query string
			last  int64
		}{
			{"DELETE FROM trips WHERE id > $1", lastTrip},
			{"DELETE FROM vehicles WHERE id > $1", lastVehicle},
			{"DELETE FROM drivers WHERE id > $1", lastDriver},
		} {
			if _, err := pool.Exec(ctx, cleanup.query, cleanup.last); err != nil {
				t.Error(err)
			}
		}
	})
}

type syncWireResult struct {
	Index             int    `json:"index"`
	ExternalID        string `json:"external_id"`
	Result            string `json:"result"`
	TripID            *int64 `json:"trip_id"`
	Error             string `json:"error"`
	AllocationRemoved bool   `json:"allocation_removed"`
}

type syncWireBatch struct {
	Received, Applied, Ignored, Failed int
	Results                            []syncWireResult
}

func newSyncServer(pool *pgxpool.Pool, reference store.ReferenceData, rest time.Duration) *httptest.Server {
	return httptest.NewServer(httpapi.NewRouter(pool.Ping, slog.Default(), reference, store.New(pool), rest))
}

func syncEvent(id, version string, modify func(map[string]string)) map[string]string {
	event := map[string]string{
		"external_id": id, "garage_code": "GAR01", "line_code": "L1020", "origin": "CBA", "destination": "GYN",
		"departure": "2026-12-01T20:00:00", "arrival": "2026-12-02T11:00:00", "status": "scheduled", "updated_at": version,
	}
	if modify != nil {
		modify(event)
	}
	return event
}

func postSync(ctx context.Context, server *httptest.Server, items ...any) (int, []byte, error) {
	body, err := json.Marshal(struct {
		Trips []any `json:"trips"`
	}{items})
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/sync/trips", bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	return response.StatusCode, raw, err
}

func requireSyncBatch(t *testing.T, ctx context.Context, server *httptest.Server, items ...any) syncWireBatch {
	t.Helper()
	status, body, err := postSync(ctx, server, items...)
	if err != nil || status != http.StatusOK {
		t.Fatalf("HTTP %d %s, err=%v", status, body, err)
	}
	t.Logf("HTTP %d %s", status, body)
	var response syncWireBatch
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	return response
}

func requireSyncResults(t *testing.T, response syncWireBatch, want ...string) {
	t.Helper()
	if response.Received != len(want) || len(response.Results) != len(want) ||
		response.Received != response.Applied+response.Ignored+response.Failed {
		t.Fatalf("unexpected response counters: %+v", response)
	}
	var applied, ignored, failed int
	for i, result := range response.Results {
		if result.Index != i || result.Result != want[i] {
			t.Fatalf("result %d: got %+v, want %s", i, result, want[i])
		}
		switch result.Result {
		case "applied":
			applied++
			if result.TripID == nil || result.Error != "" {
				t.Fatalf("invalid applied result: %+v", result)
			}
		case "ignored_stale":
			ignored++
			if result.TripID != nil || result.Error != "" || result.AllocationRemoved {
				t.Fatalf("invalid ignored result: %+v", result)
			}
		case "failed":
			failed++
			if result.TripID != nil || result.Error == "" || result.AllocationRemoved {
				t.Fatalf("invalid failed result: %+v", result)
			}
		}
	}
	if applied != response.Applied || ignored != response.Ignored || failed != response.Failed {
		t.Fatalf("result statuses do not match counters: %+v", response)
	}
}

func assertSyncID(t *testing.T, result syncWireResult, id int64) {
	t.Helper()
	if result.TripID == nil || *result.TripID != id {
		t.Fatalf("result %+v does not identify trip %d", result, id)
	}
}

func readSyncTrip(t *testing.T, ctx context.Context, pool *pgxpool.Pool, externalID string) (int64, tripFixture) {
	t.Helper()
	var id int64
	saved := tripFixture{externalID: externalID}
	err := pool.QueryRow(ctx, `SELECT id, garage_id, line_code, origin_code, destination_code, departure_at,
		arrival_at, rest_until, status, source_updated_at, driver_id, vehicle_id FROM trips WHERE external_id = $1`, externalID).
		Scan(&id, &saved.garage, &saved.line, &saved.origin, &saved.destination, &saved.departure,
			&saved.arrival, &saved.restUntil, &saved.status, &saved.sourceUpdatedAt, &saved.driver, &saved.vehicle)
	if err != nil {
		t.Fatal(err)
	}
	return id, saved
}

func assertSyncStored(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id int64, externalID, line, status string) {
	t.Helper()
	storedID, saved := readSyncTrip(t, ctx, pool, externalID)
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM trips WHERE external_id = $1", externalID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if storedID != id || saved.line != line || saved.status != status || count != 1 {
		t.Fatalf("unexpected persisted version: id=%d count=%d trip=%+v", storedID, count, saved)
	}
}

func assertSyncUnallocated(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id int64, externalID, status string) {
	t.Helper()
	storedID, saved := readSyncTrip(t, ctx, pool, externalID)
	if storedID != id || saved.status != status || saved.driver != nil || saved.vehicle != nil {
		t.Fatalf("expected unallocated trip %d with status %s, got %d %+v", id, status, storedID, saved)
	}
}

func assertStoredAllocation(t *testing.T, ctx context.Context, pool *pgxpool.Pool, externalID string, want tripFixture) tripFixture {
	t.Helper()
	_, saved := readSyncTrip(t, ctx, pool, externalID)
	if saved.status != "scheduled" || saved.driver == nil || saved.vehicle == nil ||
		*saved.driver != *want.driver || *saved.vehicle != *want.vehicle {
		t.Fatalf("allocation changed: %+v", saved)
	}
	return saved
}

func insertSyncAllocation(t *testing.T, ctx context.Context, pool *pgxpool.Pool, garage int64, externalID string, number uint16) (int64, tripFixture) {
	t.Helper()
	driver := insertedID(t, newDriverFixture(number, garage, nil).insert(ctx, pool))
	vehicle := insertedID(t, newVehicleFixture(number, garage, nil).insert(ctx, pool))
	allocated := newTripFixture(number, garage, fixtureRest, func(trip *tripFixture) {
		trip.externalID = externalID
		trip.driver, trip.vehicle = &driver, &vehicle
		trip.sourceUpdatedAt = time.Date(2026, time.November, 29, 0, 0, 0, 0, time.UTC)
	})
	return insertedID(t, allocated.insert(ctx, pool)), allocated
}

func insertSyncBlocker(t *testing.T, ctx context.Context, pool *pgxpool.Pool, garage int64, allocated tripFixture, shared string, number uint16) {
	t.Helper()
	driver, vehicle := allocated.driver, allocated.vehicle
	if shared == "driver" {
		other := insertedID(t, newVehicleFixture(number, garage, nil).insert(ctx, pool))
		vehicle = &other
	} else {
		other := insertedID(t, newDriverFixture(number, garage, nil).insert(ctx, pool))
		driver = &other
	}
	blocker := newTripFixture(number, garage, fixtureRest, func(trip *tripFixture) {
		trip.driver, trip.vehicle = driver, vehicle
		trip.departure = time.Date(2026, time.December, 2, 7, 0, 0, 0, time.UTC)
		trip.arrival = trip.departure.Add(2 * time.Hour)
	})
	insertedID(t, blocker.insert(ctx, pool))
}

func conflictingSyncTimes(event map[string]string) {
	event["departure"] = "2026-12-02T03:00:00"
	event["arrival"] = "2026-12-02T07:00:00"
}

type syncHTTPCall struct {
	index, status int
	body          []byte
	err           error
}

func testConcurrentSyncVersions(t *testing.T, parent context.Context, pool *pgxpool.Pool, server *httptest.Server) {
	for _, tt := range []struct {
		name, id, secondVersion string
	}{
		{"different versions", "CONC-DIFF", "2026-11-30T14:06:00Z"},
		{"equal versions", "CONC-EQUAL", originalVersion},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(parent, 8*time.Second)
			defer cancel()
			first := syncEvent(tt.id, originalVersion, func(event map[string]string) { event["line_code"] = "L1" })
			second := syncEvent(tt.id, tt.secondVersion, func(event map[string]string) {
				event["line_code"] = "L2"
				event["status"] = "cancelled"
			})
			events := [2]map[string]string{first, second}
			start := make(chan struct{})
			calls := make(chan syncHTTPCall, len(events))
			for i, event := range events {
				go func() {
					<-start
					status, body, err := postSync(ctx, server, event)
					calls <- syncHTTPCall{index: i, status: status, body: body, err: err}
				}()
			}
			close(start)

			winner, applied := -1, 0
			for range events {
				select {
				case call := <-calls:
					batch := decodeSyncCall(t, call)
					if batch.Received != 1 || batch.Failed != 0 || batch.Applied+batch.Ignored != 1 {
						t.Fatalf("unexpected concurrent response: %+v", batch)
					}
					if batch.Applied == 1 {
						winner = call.index
						applied++
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}

			if tt.secondVersion != originalVersion {
				winner = 1
			} else if applied != 1 {
				t.Fatalf("expected exactly one of the equal versions to be applied, got %d", applied)
			}
			id, saved := readSyncTrip(t, ctx, pool, tt.id)
			assertSyncStored(t, ctx, pool, id, tt.id, events[winner]["line_code"], events[winner]["status"])
			wantVersion, err := time.Parse(time.RFC3339, events[winner]["updated_at"])
			if err != nil || !saved.sourceUpdatedAt.Equal(wantVersion) {
				t.Fatalf("unexpected winning version %s, want %s", saved.sourceUpdatedAt, wantVersion)
			}
		})
	}
}

type syncExclusionBarrier struct {
	conflict chan struct{}
	resume   chan struct{}
}

func (b syncExclusionBarrier) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (b syncExclusionBarrier) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	var pgErr *pgconn.PgError
	if errors.As(data.Err, &pgErr) && pgErr.Code == "23P01" {
		close(b.conflict)
		select {
		case <-b.resume:
		case <-ctx.Done():
		}
	}
}

func testSyncFallback(t *testing.T, parent context.Context, pool *pgxpool.Pool, server *httptest.Server, reference store.ReferenceData, garage int64) {
	for _, tt := range []struct {
		name, externalID string
		number           uint16
		cancelFirst      bool
	}{
		{"newer event preserves allocation", "RETRYGUARD", 401, false},
		{"cancellation already released allocation", "RETRYCANCEL", 403, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(parent, 10*time.Second)
			defer cancel()
			id, original := insertSyncAllocation(t, ctx, pool, garage, tt.externalID, tt.number)
			insertSyncBlocker(t, ctx, pool, garage, original, "driver", tt.number+1)

			// Pause the HTTP request after PostgreSQL has rejected its first
			// statement so a second request can commit before the retry.
			barrier := syncExclusionBarrier{conflict: make(chan struct{}), resume: make(chan struct{})}
			config := pool.Config()
			config.ConnConfig.Tracer = barrier
			retryPool, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(retryPool.Close)
			retryServer := newSyncServer(retryPool, reference, fixtureRest)
			t.Cleanup(retryServer.Close)

			calls := make(chan syncHTTPCall, 1)
			go func() {
				status, body, err := postSync(ctx, retryServer, syncEvent(tt.externalID, originalVersion, conflictingSyncTimes))
				calls <- syncHTTPCall{status: status, body: body, err: err}
			}()
			select {
			case <-barrier.conflict:
			case call := <-calls:
				t.Fatalf("sync ended before the exclusion violation: HTTP %d %s, err=%v", call.status, call.body, call.err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			if tt.cancelFirst {
				requireCancellation(t, postCancel(ctx, server, id), id, http.StatusOK, "")
				assertSyncUnallocated(t, ctx, pool, id, tt.externalID, "cancelled")
			} else {
				newer := requireSyncBatch(t, ctx, server, syncEvent(tt.externalID, "2026-11-30T14:06:00Z", func(event map[string]string) {
					event["departure"], event["arrival"], event["line_code"] = "2026-12-01T16:00:00", "2026-12-01T19:00:00", "LNEW"
				}))
				requireSyncResults(t, newer, "applied")
				assertSyncID(t, newer.Results[0], id)
			}
			close(barrier.resume)

			var call syncHTTPCall
			select {
			case call = <-calls:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			response := decodeSyncCall(t, call)
			if bytes.Contains(call.body, []byte(`"allocation_removed"`)) {
				t.Fatalf("retry did not remove an allocation: %s", call.body)
			}
			if tt.cancelFirst {
				requireSyncResults(t, response, "applied")
				assertSyncID(t, response.Results[0], id)
				assertSyncUnallocated(t, ctx, pool, id, tt.externalID, "scheduled")
			} else {
				requireSyncResults(t, response, "ignored_stale")
				assertSyncStored(t, ctx, pool, id, tt.externalID, "LNEW", "scheduled")
				assertStoredAllocation(t, ctx, pool, tt.externalID, original)
			}
		})
	}
}

func decodeSyncCall(t *testing.T, call syncHTTPCall) syncWireBatch {
	t.Helper()
	if call.err != nil || call.status != http.StatusOK {
		t.Fatalf("HTTP %d %s, err=%v", call.status, call.body, call.err)
	}
	var response syncWireBatch
	if err := json.Unmarshal(call.body, &response); err != nil {
		t.Fatal(err)
	}
	return response
}
