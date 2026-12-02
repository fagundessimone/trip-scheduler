package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"trip-scheduler/internal/httpapi"
	"trip-scheduler/internal/store"
)

func TestAllocationPostgreSQL(t *testing.T) {
	pool, provider := openSchemaTestDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	applied, err := provider.UpTo(ctx, schemaVersion)
	checkMigrations(t, applied, err, schemaVersion)
	fixture := insertSchemaFixtures(t, pool)
	reference, err := store.LoadReferenceData(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(httpapi.NewRouter(pool.Ping, slog.Default(), reference, store.New(pool), fixtureRest))
	defer server.Close()
	garage := fixture.garages[0]

	t.Run("missing resources and cancelled trip", func(t *testing.T) {
		pair := insertAllocationPair(t, ctx, pool, garage, 1000)
		id := insertAllocationTrip(t, ctx, pool, garage, 1000, 0, "scheduled")
		cancelled := insertAllocationTrip(t, ctx, pool, garage, 1001, 0, "cancelled")
		requireAllocation(t, ctx, server, id+100000, pair.registration, pair.prefix, 404, "trip_not_found")
		requireAllocation(t, ctx, server, cancelled, pair.registration, pair.prefix, 409, "trip_cancelled")
		requireAllocation(t, ctx, server, id, "99999999", pair.prefix, 422, "driver_not_found")
		requireAllocation(t, ctx, server, id, pair.registration, "NOPE", 422, "vehicle_not_found")
		assertAllocationPair(t, ctx, pool, id, nil, nil)
		assertAllocationPair(t, ctx, pool, cancelled, nil, nil)
	})

	t.Run("cross-garage allocation and reallocation", func(t *testing.T) {
		first := insertAllocationPair(t, ctx, pool, fixture.garages[1], 1010)
		second := insertAllocationPair(t, ctx, pool, garage, 1011)
		id := insertAllocationTrip(t, ctx, pool, garage, 1010, 0, "scheduled")
		before := storedAllocationVersion(t, ctx, pool, id)
		requireAllocation(t, ctx, server, id, "0"+first.registration, first.prefix, 200, "")
		assertAllocationPair(t, ctx, pool, id, &first.driver, &first.vehicle)
		requireAllocation(t, ctx, server, id, second.registration, second.prefix, 200, "")
		requireAllocation(t, ctx, server, id, second.registration, second.prefix, 200, "")
		assertAllocationPair(t, ctx, pool, id, &second.driver, &second.vehicle)
		if after := storedAllocationVersion(t, ctx, pool, id); !before.Equal(after) {
			t.Fatalf("allocation changed source_updated_at: %s to %s", before, after)
		}
		other := insertAllocationTrip(t, ctx, pool, garage, 1011, 0, "scheduled")
		requireAllocation(t, ctx, server, other, first.registration, first.prefix, 200, "")
	})

	t.Run("failed reallocation preserves old pair", func(t *testing.T) {
		first := insertAllocationPair(t, ctx, pool, garage, 1020)
		second := insertAllocationPair(t, ctx, pool, garage, 1021)
		free := insertAllocationPair(t, ctx, pool, garage, 1022)
		id := insertAllocationTrip(t, ctx, pool, garage, 1020, 0, "scheduled")
		secondID := insertAllocationTrip(t, ctx, pool, garage, 1021, 0, "scheduled")
		requireAllocation(t, ctx, server, id, first.registration, first.prefix, 200, "")
		requireAllocation(t, ctx, server, secondID, second.registration, second.prefix, 200, "")
		requireAllocation(t, ctx, server, id, second.registration, free.prefix, 409, "driver_unavailable")
		requireAllocation(t, ctx, server, id, free.registration, second.prefix, 409, "vehicle_unavailable")
		assertAllocationPair(t, ctx, pool, id, &first.driver, &first.vehicle)
		assertAllocationPair(t, ctx, pool, secondID, &second.driver, &second.vehicle)
	})

	t.Run("driver rest and vehicle boundaries", func(t *testing.T) {
		testAllocationBoundaries(t, ctx, pool, server, garage)
	})
	t.Run("concurrent allocations", func(t *testing.T) {
		testConcurrentAllocationHTTP(t, ctx, pool, server, garage)
		testConcurrentReallocation(t, ctx, pool, server, garage)
	})
	t.Run("allocation concurrent with legacy cancellation", func(t *testing.T) {
		testAllocationWithCancellation(t, ctx, pool, server, garage)
	})
	t.Run("allocation concurrent with legacy rescheduling", func(t *testing.T) {
		testAllocationWithRescheduling(t, ctx, pool, server, garage)
	})
	t.Run("deadlock retry and terminal failure", func(t *testing.T) {
		testAllocationDeadlock(t, ctx, pool, server, garage)
	})
	t.Run("bigint lock keys", func(t *testing.T) {
		const resourceID int64 = 1 << 40
		driver := insertedID(t, pool.QueryRow(ctx, `INSERT INTO drivers (id, registration, name, garage_id)
			OVERRIDING SYSTEM VALUE VALUES ($1, 987654, 'Driver', $2) RETURNING id`, resourceID, garage))
		vehicle := insertedID(t, pool.QueryRow(ctx, `INSERT INTO vehicles (id, prefix, garage_id)
			OVERRIDING SYSTEM VALUE VALUES ($1, 'BIGINT', $2) RETURNING id`, resourceID, garage))
		id := insertAllocationTrip(t, ctx, pool, garage, 1600, 0, "scheduled")
		requireAllocation(t, ctx, server, id, "987654", "BIGINT", 200, "")
		assertAllocationPair(t, ctx, pool, id, &driver, &vehicle)
	})
	t.Run("database unavailable", func(t *testing.T) {
		closed, err := pgxpool.NewWithConfig(ctx, pool.Config())
		if err != nil {
			t.Fatal(err)
		}
		closed.Close()
		unavailable := newSyncServer(closed, reference, fixtureRest)
		defer unavailable.Close()
		requireAllocation(t, ctx, unavailable, 1, "12345", "40512", 503, "database_unavailable")
	})
}

func TestAllocateSeedReference(t *testing.T) {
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

	var id int64
	if err := pool.QueryRow(ctx, "SELECT id FROM trips WHERE external_id = 'V20261201001'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	before := storedAllocationVersion(t, ctx, pool, id)
	requireAllocation(t, ctx, server, id, "00012345", "40512", 200, "")
	var registration int32
	var prefix string
	err = pool.QueryRow(ctx, `SELECT d.registration, v.prefix FROM trips t
		JOIN drivers d ON d.id = t.driver_id JOIN vehicles v ON v.id = t.vehicle_id WHERE t.id = $1`, id).
		Scan(&registration, &prefix)
	if err != nil || registration != 12345 || prefix != "40512" || !before.Equal(storedAllocationVersion(t, ctx, pool, id)) {
		t.Fatalf("unexpected seed allocation: registration=%d prefix=%q error=%v", registration, prefix, err)
	}
}

type allocationPair struct {
	driver, vehicle      int64
	registration, prefix string
}

func insertAllocationPair(t *testing.T, ctx context.Context, pool *pgxpool.Pool, garage int64, number uint16) allocationPair {
	t.Helper()
	driver := newDriverFixture(number, garage, nil)
	vehicle := newVehicleFixture(number, garage, nil)
	return allocationPair{
		driver:       insertedID(t, driver.insert(ctx, pool)),
		vehicle:      insertedID(t, vehicle.insert(ctx, pool)),
		registration: strconv.Itoa(driver.registration), prefix: vehicle.prefix,
	}
}

func insertAllocationTrip(t *testing.T, ctx context.Context, pool *pgxpool.Pool, garage int64, number uint16, delay time.Duration, status string) int64 {
	t.Helper()
	fixture := newTripFixture(number, garage, fixtureRest, func(trip *tripFixture) {
		trip.departure = trip.departure.Add(delay)
		trip.arrival = trip.arrival.Add(delay)
		trip.status = status
	})
	return insertedID(t, fixture.insert(ctx, pool))
}

type allocationResponse struct {
	TripID             int64  `json:"trip_id"`
	DriverRegistration string `json:"driver_registration"`
	VehiclePrefix      string `json:"vehicle_prefix"`
	Status             string `json:"status"`
	Error              string `json:"error"`
	Message            string `json:"message"`
}

func postAllocation(ctx context.Context, server *httptest.Server, id int64, registration, prefix string) (int, allocationResponse, error) {
	body := fmt.Sprintf(`{"driver_registration":%q,"vehicle_prefix":%q}`, registration, prefix)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/trips/%d/allocate", server.URL, id), bytes.NewBufferString(body))
	if err != nil {
		return 0, allocationResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(req)
	if err != nil {
		return 0, allocationResponse{}, err
	}
	defer response.Body.Close()
	var payload allocationResponse
	err = json.NewDecoder(response.Body).Decode(&payload)
	return response.StatusCode, payload, err
}

func requireAllocation(t *testing.T, ctx context.Context, server *httptest.Server, id int64, registration, prefix string, wantStatus int, wantCode string) {
	t.Helper()
	status, body, err := postAllocation(ctx, server, id, registration, prefix)
	if err != nil || status != wantStatus || body.Error != wantCode {
		t.Fatalf("allocation HTTP %d %+v (err=%v), want %d %s", status, body, err, wantStatus, wantCode)
	}
	if status == http.StatusOK && (body.TripID != id || body.DriverRegistration != registration ||
		body.VehiclePrefix != prefix || body.Status != "allocated") {
		t.Fatalf("unexpected successful allocation response: %+v", body)
	}
	if wantCode == "driver_unavailable" && (!strings.Contains(body.Message, "sobreposição") || !strings.Contains(body.Message, "descanso insuficiente")) {
		t.Fatalf("incomplete driver conflict message: %q", body.Message)
	}
}

func assertAllocationPair(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id int64, driver, vehicle *int64) {
	t.Helper()
	var gotDriver, gotVehicle *int64
	if err := pool.QueryRow(ctx, "SELECT driver_id, vehicle_id FROM trips WHERE id = $1", id).Scan(&gotDriver, &gotVehicle); err != nil {
		t.Fatal(err)
	}
	equal := func(a, b *int64) bool {
		return a == b || (a != nil && b != nil && *a == *b)
	}
	if !equal(gotDriver, driver) || !equal(gotVehicle, vehicle) {
		t.Fatalf("unexpected allocation for trip %d: driver=%v, vehicle=%v", id, gotDriver, gotVehicle)
	}
}

func storedAllocationVersion(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id int64) time.Time {
	t.Helper()
	var version time.Time
	if err := pool.QueryRow(ctx, "SELECT source_updated_at FROM trips WHERE id = $1", id).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}

func testAllocationBoundaries(t *testing.T, ctx context.Context, pool *pgxpool.Pool, server *httptest.Server, garage int64) {
	for i, tt := range []struct {
		name, shared, code string
		delay              time.Duration
	}{
		{"driver overlap", "driver", "driver_unavailable", time.Hour},
		{"rest one minute too short after", "driver", "driver_unavailable", 10*time.Hour - time.Minute},
		{"rest one microsecond too short", "driver", "driver_unavailable", 10*time.Hour - time.Microsecond},
		{"rest exact after", "driver", "", 10 * time.Hour},
		{"rest one minute too short before", "driver", "driver_unavailable", -10*time.Hour + time.Minute},
		{"rest exact before", "driver", "", -10 * time.Hour},
		{"vehicle overlap", "vehicle", "vehicle_unavailable", time.Hour},
		{"vehicle exact boundary", "vehicle", "", 2 * time.Hour},
	} {
		t.Run(tt.name, func(t *testing.T) {
			base := uint16(1100 + 2*i)
			first := insertAllocationPair(t, ctx, pool, garage, base)
			second := insertAllocationPair(t, ctx, pool, garage, base+1)
			id := insertAllocationTrip(t, ctx, pool, garage, base, 0, "scheduled")
			candidate := insertAllocationTrip(t, ctx, pool, garage, base+1, tt.delay, "scheduled")
			requireAllocation(t, ctx, server, id, first.registration, first.prefix, 200, "")
			if tt.shared == "driver" {
				second.driver, second.registration = first.driver, first.registration
			} else {
				second.vehicle, second.prefix = first.vehicle, first.prefix
			}
			if tt.code == "" {
				requireAllocation(t, ctx, server, candidate, second.registration, second.prefix, 200, "")
				assertAllocationPair(t, ctx, pool, candidate, &second.driver, &second.vehicle)
			} else {
				requireAllocation(t, ctx, server, candidate, second.registration, second.prefix, 409, tt.code)
				assertAllocationPair(t, ctx, pool, candidate, nil, nil)
			}
		})
	}
}

func testConcurrentAllocationHTTP(t *testing.T, parent context.Context, pool *pgxpool.Pool, server *httptest.Server, garage int64) {
	for i, shared := range []string{"pair", "driver", "vehicle"} {
		t.Run("same "+shared, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(parent, 10*time.Second)
			defer cancel()
			base := uint16(1200 + 20*i)
			wantCode := shared + "_unavailable"
			if shared == "pair" {
				wantCode = "driver_unavailable"
			}
			var ids [10]int64
			var pairs [10]allocationPair
			for i := range ids {
				ids[i] = insertAllocationTrip(t, ctx, pool, garage, base+uint16(i), 0, "scheduled")
				pairs[i] = insertAllocationPair(t, ctx, pool, garage, base+uint16(i))
				if shared != "vehicle" {
					pairs[i].driver, pairs[i].registration = pairs[0].driver, pairs[0].registration
				}
				if shared != "driver" {
					pairs[i].vehicle, pairs[i].prefix = pairs[0].vehicle, pairs[0].prefix
				}
			}

			winner, conflicts := -1, 0
			for i, got := range concurrentAllocationResults(t, ctx, server, ids[:], pairs[:]) {
				switch {
				case got.status == 200 && got.body.TripID == ids[i] && winner == -1:
					winner = i
				case got.status == 409 && (got.body.Error == wantCode || shared == "pair" && got.body.Error == "vehicle_unavailable"):
					conflicts++
				default:
					t.Errorf("unexpected concurrent result: %+v", got)
				}
			}
			if winner < 0 || conflicts != 9 {
				t.Fatalf("expected one winner and nine conflicts, got winner=%d conflicts=%d", winner, conflicts)
			}
			for i, id := range ids {
				if i == winner {
					assertAllocationPair(t, ctx, pool, id, &pairs[i].driver, &pairs[i].vehicle)
				} else {
					assertAllocationPair(t, ctx, pool, id, nil, nil)
				}
			}
			t.Logf("10 requests: HTTP 200=1, 409=%d, 500=0; trips allocated=1", conflicts)
		})
	}
}

type allocationOutcome struct {
	index, status int
	body          allocationResponse
	err           error
}

func concurrentAllocationResults(t *testing.T, ctx context.Context, server *httptest.Server, ids []int64, pairs []allocationPair) []allocationOutcome {
	t.Helper()
	start := make(chan struct{})
	results := make(chan allocationOutcome, len(ids))
	var workers sync.WaitGroup
	for i, id := range ids {
		workers.Go(func() {
			<-start
			status, body, err := postAllocation(ctx, server, id, pairs[i].registration, pairs[i].prefix)
			results <- allocationOutcome{i, status, body, err}
		})
	}
	close(start)
	go func() {
		workers.Wait()
		close(results)
	}()
	ordered := make([]allocationOutcome, len(ids))
	for i := 0; i < len(ids); i++ {
		select {
		case got, ok := <-results:
			if !ok || got.err != nil {
				t.Fatalf("concurrent allocation ended early: %+v", got)
			}
			ordered[got.index] = got
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	return ordered
}

func testConcurrentReallocation(t *testing.T, parent context.Context, pool *pgxpool.Pool, server *httptest.Server, garage int64) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	first := insertAllocationPair(t, ctx, pool, garage, 1280)
	second := insertAllocationPair(t, ctx, pool, garage, 1281)
	ids := []int64{
		insertAllocationTrip(t, ctx, pool, garage, 1280, 0, "scheduled"),
		insertAllocationTrip(t, ctx, pool, garage, 1281, 0, "scheduled"),
	}
	for _, got := range concurrentAllocationResults(t, ctx, server, ids, []allocationPair{first, second}) {
		if got.status != 200 {
			t.Fatalf("distinct resources returned %+v", got)
		}
	}
	assertAllocationPair(t, ctx, pool, ids[0], &first.driver, &first.vehicle)
	assertAllocationPair(t, ctx, pool, ids[1], &second.driver, &second.vehicle)

	same := insertAllocationTrip(t, ctx, pool, garage, 1282, 0, "scheduled")
	third := insertAllocationPair(t, ctx, pool, garage, 1282)
	fourth := insertAllocationPair(t, ctx, pool, garage, 1283)
	for _, got := range concurrentAllocationResults(t, ctx, server, []int64{same, same}, []allocationPair{third, fourth}) {
		if got.status != 200 {
			t.Fatalf("serializable allocations of the same trip returned %+v", got)
		}
	}
	_, saved := readSyncTrip(t, ctx, pool, "FIX01282")
	if saved.driver == nil || saved.vehicle == nil ||
		!((*saved.driver == third.driver && *saved.vehicle == third.vehicle) ||
			(*saved.driver == fourth.driver && *saved.vehicle == fourth.vehicle)) {
		t.Fatalf("concurrent requests persisted a mixed pair: %+v", saved)
	}

	pending := insertAllocationTrip(t, ctx, pool, garage, 1283, 0, "scheduled")
	contended := insertAllocationPair(t, ctx, pool, garage, 1284)
	got := concurrentAllocationResults(t, ctx, server, []int64{ids[0], pending}, []allocationPair{contended, contended})
	switch {
	case got[0].status == 200 && got[1].status == 409:
		assertAllocationPair(t, ctx, pool, ids[0], &contended.driver, &contended.vehicle)
		assertAllocationPair(t, ctx, pool, pending, nil, nil)
	case got[0].status == 409 && got[1].status == 200:
		assertAllocationPair(t, ctx, pool, ids[0], &first.driver, &first.vehicle)
		assertAllocationPair(t, ctx, pool, pending, &contended.driver, &contended.vehicle)
	default:
		t.Fatalf("reallocation and allocation returned %+v", got)
	}
}

func testAllocationWithCancellation(t *testing.T, parent context.Context, pool *pgxpool.Pool, server *httptest.Server, garage int64) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	id := insertAllocationTrip(t, ctx, pool, garage, 1400, 0, "scheduled")
	pair := insertAllocationPair(t, ctx, pool, garage, 1400)
	event := syncEvent("FIX01400", "2026-12-01T21:00:00Z", func(item map[string]string) {
		item["status"] = "cancelled"
	})
	got, synced := raceAllocationAndSync(t, ctx, server, id, pair, event)
	if got.status != 200 && (got.status != 409 || got.body.Error != "trip_cancelled") {
		t.Fatalf("unexpected allocation result: %+v", got)
	}
	requireSyncResults(t, synced, "applied")
	assertSyncUnallocated(t, ctx, pool, id, "FIX01400", "cancelled")
}

func testAllocationWithRescheduling(t *testing.T, parent context.Context, pool *pgxpool.Pool, server *httptest.Server, garage int64) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	id := insertAllocationTrip(t, ctx, pool, garage, 1410, 0, "scheduled")
	pair := insertAllocationPair(t, ctx, pool, garage, 1410)
	blocker := insertAllocationTrip(t, ctx, pool, garage, 1411, 11*time.Hour, "scheduled")
	other := insertAllocationPair(t, ctx, pool, garage, 1411)
	requireAllocation(t, ctx, server, blocker, pair.registration, other.prefix, 200, "")

	got, synced := raceAllocationAndSync(t, ctx, server, id, pair,
		syncEvent("FIX01410", "2026-12-01T21:00:00Z", conflictingSyncTimes))
	if got.status != 200 && (got.status != 409 || got.body.Error != "driver_unavailable") {
		t.Fatalf("unexpected allocation response during rescheduling: %+v", got)
	}
	requireSyncResults(t, synced, "applied")
	if synced.Results[0].AllocationRemoved != (got.status == 200) {
		t.Fatalf("unexpected rescheduling result: allocation=%+v sync=%+v", got, synced)
	}
	_, rescheduled := readSyncTrip(t, ctx, pool, "FIX01410")
	if !rescheduled.departure.Equal(time.Date(2026, time.December, 2, 7, 0, 0, 0, time.UTC)) {
		t.Fatalf("legacy rescheduling did not persist: %+v", rescheduled)
	}
	assertSyncUnallocated(t, ctx, pool, id, "FIX01410", "scheduled")
	assertAllocationPair(t, ctx, pool, blocker, &pair.driver, &other.vehicle)

	pending := insertAllocationTrip(t, ctx, pool, garage, 1412, 0, "scheduled")
	free := insertAllocationPair(t, ctx, pool, garage, 1412)
	got, synced = raceAllocationAndSync(t, ctx, server, pending, free,
		syncEvent("FIX01412", originalVersion, conflictingSyncTimes))
	if got.status != 200 {
		t.Fatalf("an older event interfered with an allocation: %+v", got)
	}
	requireSyncResults(t, synced, "ignored_stale")
	assertAllocationPair(t, ctx, pool, pending, &free.driver, &free.vehicle)
}

func raceAllocationAndSync(t *testing.T, ctx context.Context, server *httptest.Server, id int64, pair allocationPair, event map[string]string) (allocationOutcome, syncWireBatch) {
	t.Helper()
	start := make(chan struct{})
	allocation := make(chan allocationOutcome, 1)
	syncResult := make(chan syncHTTPCall, 1)
	go func() {
		<-start
		status, body, err := postAllocation(ctx, server, id, pair.registration, pair.prefix)
		allocation <- allocationOutcome{status: status, body: body, err: err}
	}()
	go func() {
		<-start
		status, body, err := postSync(ctx, server, event)
		syncResult <- syncHTTPCall{status: status, body: body, err: err}
	}()
	close(start)
	var got allocationOutcome
	select {
	case got = <-allocation:
		if got.err != nil {
			t.Fatal(got.err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case synced := <-syncResult:
		return got, decodeSyncCall(t, synced)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return allocationOutcome{}, syncWireBatch{}
	}
}

func testAllocationDeadlock(t *testing.T, ctx context.Context, pool *pgxpool.Pool, server *httptest.Server, garage int64) {
	// A test-only trigger makes both the retry and its upper bound observable.
	if _, err := pool.Exec(ctx, `
		CREATE SEQUENCE allocation_deadlock_attempt;
		CREATE FUNCTION test_allocation_deadlock() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.external_id IN ('FIX01500', 'FIX01501') THEN
				IF nextval('allocation_deadlock_attempt') = 1 OR NEW.external_id = 'FIX01501' THEN
					RAISE EXCEPTION 'forced deadlock for test' USING ERRCODE = '40P01';
				END IF;
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER test_allocation_deadlock BEFORE UPDATE OF driver_id ON trips
		FOR EACH ROW EXECUTE FUNCTION test_allocation_deadlock();
	`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, `DROP TRIGGER test_allocation_deadlock ON trips;
			DROP FUNCTION test_allocation_deadlock();
			DROP SEQUENCE allocation_deadlock_attempt;`); err != nil {
			t.Error(err)
		}
	})
	first := insertAllocationPair(t, ctx, pool, garage, 1500)
	retried := insertAllocationTrip(t, ctx, pool, garage, 1500, 0, "scheduled")
	requireAllocation(t, ctx, server, retried, first.registration, first.prefix, 200, "")
	assertAllocationPair(t, ctx, pool, retried, &first.driver, &first.vehicle)

	second := insertAllocationPair(t, ctx, pool, garage, 1501)
	exhausted := insertAllocationTrip(t, ctx, pool, garage, 1501, 0, "scheduled")
	requireAllocation(t, ctx, server, exhausted, second.registration, second.prefix, 500, "internal_error")
	assertAllocationPair(t, ctx, pool, exhausted, nil, nil)
	var attempts int
	if err := pool.QueryRow(ctx, "SELECT last_value FROM allocation_deadlock_attempt").Scan(&attempts); err != nil || attempts != 4 {
		t.Fatalf("expected two attempts for each trip, got %d, error=%v", attempts, err)
	}
}
