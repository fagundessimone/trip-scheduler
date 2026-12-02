package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"trip-scheduler/internal/store"
	"trip-scheduler/internal/trip"
)

func TestDailyScheduleSeedReference(t *testing.T) {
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
	first, _ := requireDailySchedule(t, ctx, server, "GAR01", "2026-12-01")
	item := findScheduleTrip(t, first, "V20261201001")
	if item.Origin != "CBA" || item.Destination != "GYN" || item.Departure != "2026-12-01T20:00:00" ||
		item.Arrival != "2026-12-02T11:00:00" || item.Situation != "P" || item.Allocation != nil {
		t.Fatalf("unexpected reference trip: %+v", item)
	}
	second, _ := requireDailySchedule(t, ctx, server, "GAR01", "2026-12-02")
	if slices.Contains(scheduleIDs(second), "V20261201001") {
		t.Fatal("reference trip appeared on the arrival day")
	}
}

func TestDailySchedulePostgreSQL(t *testing.T) {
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

	t.Run("per-origin dates and midnight", func(t *testing.T) {
		midnight := time.Date(2026, time.December, 2, 4, 0, 0, 0, time.UTC)
		sameInstant := midnight.Add(-30 * time.Minute)
		insertDatedTrip(t, ctx, pool, garage, 1900, "CBANIGHT", "CBA", "GYN", sameInstant, "scheduled")
		insertDatedTrip(t, ctx, pool, garage, 1901, "GYNSAMETIME", "GYN", "CBA", sameInstant, "scheduled")
		insertDatedTrip(t, ctx, pool, garage, 1902, "BEFORE", "CBA", "GYN", midnight.Add(-time.Microsecond), "scheduled")
		insertDatedTrip(t, ctx, pool, garage, 1903, "MIDNIGHT", "CBA", "GYN", midnight, "scheduled")
		insertDatedTrip(t, ctx, pool, garage, 1904, "AFTER", "CBA", "GYN", midnight.Add(time.Microsecond), "scheduled")
		insertDatedTrip(t, ctx, pool, fixture.garages[1], 1905, "OTHERGARAGE", "CBA", "GYN", sameInstant, "scheduled")

		first, _ := requireDailySchedule(t, ctx, server, "GAR01", "2026-12-01")
		second, _ := requireDailySchedule(t, ctx, server, "GAR01", "2026-12-02")
		assertScheduleIDs(t, first, "CBANIGHT", "BEFORE")
		assertScheduleIDs(t, second, "GYNSAMETIME", "MIDNIGHT", "AFTER")
		if first.Trips[0].Departure != "2026-12-01T23:30:00" || first.Trips[0].Arrival != "2026-12-02T02:30:00" ||
			first.Trips[1].Departure != "2026-12-01T23:59:59" ||
			second.Trips[0].Departure != "2026-12-02T00:30:00" || second.Trips[1].Departure != "2026-12-02T00:00:00" ||
			second.Trips[2].Departure != "2026-12-02T00:00:00" {
			t.Fatalf("unexpected local times: first=%+v second=%+v", first, second)
		}
		other, _ := requireDailySchedule(t, ctx, server, "GAR02", "2026-12-01")
		assertScheduleIDs(t, other, "OTHERGARAGE")
	})

	t.Run("operational situations and stable ordering", func(t *testing.T) {
		at := time.Date(2026, time.December, 4, 18, 0, 0, 0, time.UTC)
		insertDatedTrip(t, ctx, pool, garage, 1910, "ORDER-Z", "GYN", "CBA", at, "cancelled")
		id := insertDatedTrip(t, ctx, pool, garage, 1911, "EARLY", "CBA", "GYN", at.Add(-time.Hour), "scheduled")
		insertDatedTrip(t, ctx, pool, garage, 1912, "ORDER-A", "CBA", "GYN", at, "scheduled")
		pair := insertAllocationPair(t, ctx, pool, garage, 1911)
		requireAllocation(t, ctx, server, id, pair.registration, pair.prefix, 200, "")

		got, raw := requireDailySchedule(t, ctx, server, "GAR01", "2026-12-04")
		t.Logf("HTTP 200 %s", raw)
		assertScheduleIDs(t, got, "EARLY", "ORDER-A", "ORDER-Z")
		assertScheduleSituation(t, got.Trips[0], "scheduled", "A", &pair)
		assertScheduleSituation(t, got.Trips[1], "scheduled", "P", nil)
		assertScheduleSituation(t, got.Trips[2], "cancelled", "C", nil)
		if got.Trips[0].Allocation.DriverName != "Driver 1911" {
			t.Fatalf("unexpected driver name: %+v", got.Trips[0].Allocation)
		}
	})

	t.Run("postgres session timezone independence", func(t *testing.T) {
		_, want := requireDailySchedule(t, ctx, server, "GAR01", "2026-12-02")
		for _, zone := range []string{"UTC", "Pacific/Auckland"} {
			cfg := pool.Config()
			cfg.ConnConfig.RuntimeParams["timezone"] = zone
			sessionPool, err := pgxpool.NewWithConfig(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(sessionPool.Close)
			var actual string
			if err := sessionPool.QueryRow(ctx, "SHOW TimeZone").Scan(&actual); err != nil || actual != zone {
				t.Fatalf("session timezone: got %s, want %s, error=%v", actual, zone, err)
			}
			sessionServer := newSyncServer(sessionPool, reference, fixtureRest)
			t.Cleanup(sessionServer.Close)
			_, got := requireDailySchedule(t, ctx, sessionServer, "GAR01", "2026-12-02")
			if got != want {
				t.Fatalf("schedule changed with TimeZone=%s: %s", zone, got)
			}
		}
	})

	t.Run("empty, missing garage and database errors", func(t *testing.T) {
		got, raw := requireDailySchedule(t, ctx, server, "GAR01", "2026-12-25")
		assertScheduleIDs(t, got)
		if raw != "{\"garage_code\":\"GAR01\",\"date\":\"2026-12-25\",\"trips\":[]}\n" {
			t.Fatalf("unexpected empty JSON: %s", raw)
		}
		assertScheduleHTTPError(t, ctx, server, "GAR99", 404, "garage_not_found")
		partial := store.NewReferenceData([]trip.Garage{{ID: garage, Code: "GAR01"}}, nil)
		missingTerminal := newSyncServer(pool, partial, fixtureRest)
		defer missingTerminal.Close()
		assertScheduleHTTPError(t, ctx, missingTerminal, "GAR01", 500, "internal_error")
		origin, _ := reference.Terminal("CBA")
		destination, _ := reference.Terminal("GYN")
		destination.Timezone, destination.Location = "UTC", time.UTC
		stale := store.NewReferenceData([]trip.Garage{{ID: garage, Code: "GAR01"}}, []trip.Terminal{origin, destination})
		staleServer := newSyncServer(pool, stale, fixtureRest)
		defer staleServer.Close()
		assertScheduleHTTPError(t, ctx, staleServer, "GAR01", 500, "internal_error")

		closed, err := pgxpool.NewWithConfig(ctx, pool.Config())
		if err != nil {
			t.Fatal(err)
		}
		closed.Close()
		unavailable := newSyncServer(closed, reference, fixtureRest)
		defer unavailable.Close()
		assertScheduleHTTPError(t, ctx, unavailable, "GAR01", 503, "database_unavailable")
	})

	t.Run("sync allocate and cancel reflected immediately", func(t *testing.T) {
		pair := insertAllocationPair(t, ctx, pool, garage, 1920)
		result := requireSyncBatch(t, ctx, server, scheduleSyncEvent("FLOW", "2026-12-07T12:00:00Z", "2026-12-08"))
		requireSyncResults(t, result, "applied")
		id := *result.Results[0].TripID
		daily, _ := requireDailySchedule(t, ctx, server, "GAR01", "2026-12-08")
		assertScheduleSituation(t, findScheduleTrip(t, daily, "FLOW"), "scheduled", "P", nil)
		requireAllocation(t, ctx, server, id, pair.registration, pair.prefix, 200, "")
		daily, _ = requireDailySchedule(t, ctx, server, "GAR01", "2026-12-08")
		assertScheduleSituation(t, findScheduleTrip(t, daily, "FLOW"), "scheduled", "A", &pair)
		requireCancellation(t, postCancel(ctx, server, id), id, 200, "")
		daily, _ = requireDailySchedule(t, ctx, server, "GAR01", "2026-12-08")
		assertScheduleSituation(t, findScheduleTrip(t, daily, "FLOW"), "cancelled", "C", nil)
	})

	t.Run("legacy rescheduling changes dates and allocations", func(t *testing.T) {
		pair := insertAllocationPair(t, ctx, pool, garage, 1930)
		result := requireSyncBatch(t, ctx, server, scheduleSyncEvent("MOVE", "2026-12-07T12:00:00Z", "2026-12-10"))
		requireSyncResults(t, result, "applied")
		id := *result.Results[0].TripID
		requireAllocation(t, ctx, server, id, pair.registration, pair.prefix, 200, "")
		result = requireSyncBatch(t, ctx, server, scheduleSyncEvent("MOVE", "2026-12-07T13:00:00Z", "2026-12-11"))
		requireSyncResults(t, result, "applied")
		assertSyncID(t, result.Results[0], id)
		before, _ := requireDailySchedule(t, ctx, server, "GAR01", "2026-12-10")
		assertScheduleIDs(t, before)
		compatible, _ := requireDailySchedule(t, ctx, server, "GAR01", "2026-12-11")
		assertScheduleSituation(t, findScheduleTrip(t, compatible, "MOVE"), "scheduled", "A", &pair)

		blocker := requireSyncBatch(t, ctx, server, scheduleSyncEvent("BLOCK", "2026-12-07T12:00:00Z", "2026-12-12"))
		requireSyncResults(t, blocker, "applied")
		requireAllocation(t, ctx, server, *blocker.Results[0].TripID, pair.registration, pair.prefix, 200, "")
		result = requireSyncBatch(t, ctx, server, scheduleSyncEvent("MOVE", "2026-12-07T14:00:00Z", "2026-12-12"))
		requireSyncResults(t, result, "applied")
		assertSyncID(t, result.Results[0], id)
		if !result.Results[0].AllocationRemoved {
			t.Fatalf("expected allocation to be removed: %+v", result)
		}
		before, _ = requireDailySchedule(t, ctx, server, "GAR01", "2026-12-11")
		assertScheduleIDs(t, before)
		conflicting, _ := requireDailySchedule(t, ctx, server, "GAR01", "2026-12-12")
		assertScheduleIDs(t, conflicting, "BLOCK", "MOVE")
		assertScheduleSituation(t, conflicting.Trips[0], "scheduled", "A", &pair)
		assertScheduleSituation(t, conflicting.Trips[1], "scheduled", "P", nil)
	})
}

type scheduleWire struct {
	GarageCode string `json:"garage_code"`
	Date       string
	Trips      []scheduleWireTrip
}

type scheduleWireTrip struct {
	ExternalID  string `json:"external_id"`
	Origin      string
	Destination string
	Departure   string
	Arrival     string
	Status      string
	Situation   string
	Allocation  *struct {
		DriverRegistration int32  `json:"driver_registration"`
		DriverName         string `json:"driver_name"`
		VehiclePrefix      string `json:"vehicle_prefix"`
	}
}

func getDailySchedule(ctx context.Context, server *httptest.Server, garage, date string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/garages/%s/daily-schedule?date=%s", server.URL, garage, date), nil)
	if err != nil {
		return 0, nil, err
	}
	response, err := server.Client().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

func requireDailySchedule(t *testing.T, ctx context.Context, server *httptest.Server, garage, date string) (scheduleWire, string) {
	t.Helper()
	status, body, err := getDailySchedule(ctx, server, garage, date)
	if err != nil || status != http.StatusOK {
		t.Fatalf("schedule got HTTP %d %s, error=%v", status, body, err)
	}
	var got scheduleWire
	if err := json.Unmarshal(body, &got); err != nil || got.GarageCode != garage || got.Date != date || got.Trips == nil {
		t.Fatalf("unexpected schedule %s, error=%v", body, err)
	}
	return got, string(body)
}

func assertScheduleHTTPError(t *testing.T, ctx context.Context, server *httptest.Server, garage string, wantStatus int, code string) {
	t.Helper()
	status, body, err := getDailySchedule(ctx, server, garage, "2026-12-01")
	var got struct{ Error string }
	decodeErr := json.Unmarshal(body, &got)
	if err != nil || decodeErr != nil || status != wantStatus || got.Error != code {
		t.Fatalf("schedule got HTTP %d %s, errors=%v %v, want %d %s", status, body, err, decodeErr, wantStatus, code)
	}
}

func insertDatedTrip(t *testing.T, ctx context.Context, pool *pgxpool.Pool, garage int64, number uint16,
	externalID, origin, destination string, departure time.Time, status string) int64 {
	t.Helper()
	input := newTripFixture(number, garage, fixtureRest, func(item *tripFixture) {
		item.externalID, item.origin, item.destination = externalID, origin, destination
		item.departure, item.arrival, item.status = departure, departure.Add(2*time.Hour), status
	})
	return insertedID(t, input.insert(ctx, pool))
}

func scheduleIDs(schedule scheduleWire) []string {
	ids := make([]string, 0, len(schedule.Trips))
	for _, item := range schedule.Trips {
		ids = append(ids, item.ExternalID)
	}
	return ids
}

func assertScheduleIDs(t *testing.T, schedule scheduleWire, want ...string) {
	t.Helper()
	if got := scheduleIDs(schedule); !slices.Equal(got, want) {
		t.Fatalf("schedule ids=%v, want %v", got, want)
	}
}

func findScheduleTrip(t *testing.T, schedule scheduleWire, id string) scheduleWireTrip {
	t.Helper()
	for _, item := range schedule.Trips {
		if item.ExternalID == id {
			return item
		}
	}
	t.Fatalf("trip %q not found in %v", id, scheduleIDs(schedule))
	return scheduleWireTrip{}
}

func assertScheduleSituation(t *testing.T, item scheduleWireTrip, status, situation string, pair *allocationPair) {
	t.Helper()
	if item.Status != status || item.Situation != situation {
		t.Fatalf("got %+v, want status=%s situation=%s", item, status, situation)
	}
	if pair == nil {
		if item.Allocation != nil {
			t.Fatalf("expected null allocation, got %+v", item.Allocation)
		}
		return
	}
	if item.Allocation == nil || fmt.Sprint(item.Allocation.DriverRegistration) != pair.registration ||
		item.Allocation.VehiclePrefix != pair.prefix || item.Allocation.DriverName == "" {
		t.Fatalf("unexpected allocation: %+v", item.Allocation)
	}
}

func scheduleSyncEvent(id, version, date string) map[string]string {
	return syncEvent(id, version, func(event map[string]string) {
		event["departure"], event["arrival"] = date+"T08:00:00", date+"T14:00:00"
	})
}
