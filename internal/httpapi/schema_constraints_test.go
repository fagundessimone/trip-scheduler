package httpapi_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type schemaFixtures struct {
	garages  [2]int64
	drivers  [2]int64
	vehicles [2]int64
}

func insertSchemaFixtures(t *testing.T, pool *pgxpool.Pool) schemaFixtures {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var fixture schemaFixtures
	_, err := pool.Exec(ctx, `INSERT INTO terminals (code, city, timezone)
		VALUES ('CBA', 'Cuiabá', 'America/Cuiaba'), ('GYN', 'Goiânia', 'America/Sao_Paulo')`)
	if err != nil {
		t.Fatal(err)
	}
	for i, code := range [2]string{"GAR01", "GAR02"} {
		number := uint16(i + 1)
		garage := newGarageFixture(number, func(garage *garageFixture) { garage.code = code })
		fixture.garages[i] = insertedID(t, garage.insert(ctx, pool))
		driver := newDriverFixture(number, fixture.garages[i], func(driver *driverFixture) { driver.registration = i + 1 })
		fixture.drivers[i] = insertedID(t, driver.insert(ctx, pool))
		vehicle := newVehicleFixture(number, fixture.garages[i], func(vehicle *vehicleFixture) {
			vehicle.prefix = [2]string{"BUS1", "BUS2"}[i]
		})
		fixture.vehicles[i] = insertedID(t, vehicle.insert(ctx, pool))
	}
	return fixture
}

func testReferenceConstraints(t *testing.T, pool *pgxpool.Pool, fixture schemaFixtures) {
	const garage = "INSERT INTO garages (code, name) VALUES ($1, 'Garage')"
	const driver = "INSERT INTO drivers (registration, name, garage_id) VALUES ($1, 'Driver', $2)"
	const vehicle = "INSERT INTO vehicles (prefix, garage_id) VALUES ($1, $2)"
	const terminal = "INSERT INTO terminals (code, city, timezone) VALUES ($1, 'City', 'America/Sao_Paulo')"
	for _, tt := range []struct {
		name, sql, state, constraint string
		args                         []any
	}{
		{"unknown driver garage", driver, "23503", "drivers_garage_fkey", []any{3, -1}},
		{"unknown vehicle garage", vehicle, "23503", "vehicles_garage_fkey", []any{"BUS3", -1}},
		{"duplicate garage", garage, "23505", "garages_code_key", []any{"GAR01"}},
		{"invalid garage code", garage, "23514", "garages_code_format", []any{"Gar03"}},
		{"duplicate registration", driver, "23505", "drivers_registration_key", []any{1, fixture.garages[0]}},
		{"registration too large", driver, "23514", "drivers_registration_range", []any{100000000, fixture.garages[0]}},
		{"duplicate prefix", vehicle, "23505", "vehicles_prefix_key", []any{"BUS1", fixture.garages[0]}},
		{"prefix too long", vehicle, "23514", "vehicles_prefix_format", []any{"BUS1234", fixture.garages[0]}},
		{"invalid terminal code", terminal, "23514", "terminals_code_format", []any{"G1N"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, err := pool.Exec(ctx, tt.sql, tt.args...)
			checkConstraint(t, err, tt.state, tt.constraint)
		})
	}
}

func testTripConstraints(t *testing.T, pool *pgxpool.Pool, fixture schemaFixtures) {
	base := newTripFixture(1, fixture.garages[0], fixtureRest, nil)
	driver, vehicle := &fixture.drivers[0], &fixture.vehicles[0]
	missingResource := int64(-1)
	for _, tt := range []struct {
		name, state, constraint string
		modify                  func(*tripFixture)
	}{
		{name: "without allocation"},
		{name: "cancelled without allocation", modify: func(trip *tripFixture) { trip.status = "cancelled" }},
		{name: "with allocation", modify: func(trip *tripFixture) { trip.driver, trip.vehicle = driver, vehicle }},
		{name: "cross-garage allocation", modify: func(trip *tripFixture) {
			trip.driver, trip.vehicle = &fixture.drivers[1], &fixture.vehicles[1]
		}},
		{"unknown trip garage", "23503", "trips_garage_fkey", func(trip *tripFixture) { trip.garage = -1 }},
		{"unknown origin", "23503", "trips_origin_fkey", func(trip *tripFixture) { trip.origin = "XXX" }},
		{"unknown destination", "23503", "trips_destination_fkey", func(trip *tripFixture) { trip.destination = "XXX" }},
		{"unknown driver", "23503", "trips_driver_fkey", func(trip *tripFixture) { trip.driver, trip.vehicle = &missingResource, vehicle }},
		{"unknown vehicle", "23503", "trips_vehicle_fkey", func(trip *tripFixture) { trip.driver, trip.vehicle = driver, &missingResource }},
		{"duplicate external ID", "23505", "trips_external_id_key", func(trip *tripFixture) { trip.externalID = base.externalID }},
		{"external ID too long", "23514", "trips_external_id_format", func(trip *tripFixture) { trip.externalID = "ABCDEFGHIJKLM" }},
		{"non-ASCII external ID", "23514", "trips_external_id_format", func(trip *tripFixture) { trip.externalID = "VIAGÉM" }},
		{"line code too long", "23514", "trips_line_code_format", func(trip *tripFixture) { trip.line = "ABCDEFG" }},
		{"line code with space", "23514", "trips_line_code_format", func(trip *tripFixture) { trip.line = "L 1" }},
		{"invalid status", "23514", "trips_status_valid", func(trip *tripFixture) { trip.status = "pending" }},
		{"arrival before departure", "23514", "trips_arrival_after_departure", func(trip *tripFixture) {
			trip.arrival = trip.departure.Add(-time.Minute)
		}},
		{"arrival equals departure", "23514", "trips_arrival_after_departure", func(trip *tripFixture) { trip.arrival = trip.departure }},
		{"rest before arrival", "23514", "trips_rest_after_arrival", func(trip *tripFixture) {
			trip.restUntil = trip.arrival.Add(-time.Minute)
		}},
		{"only driver", "23514", "trips_allocation_is_pair", func(trip *tripFixture) { trip.driver = driver }},
		{"only vehicle", "23514", "trips_allocation_is_pair", func(trip *tripFixture) { trip.vehicle = vehicle }},
		{"cancelled trip with allocation", "23514", "trips_cancelled_has_no_allocation", func(trip *tripFixture) {
			trip.status, trip.driver, trip.vehicle = "cancelled", driver, vehicle
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, tx := beginSchemaTest(t, pool)
			insertedID(t, base.insert(ctx, tx))
			trip := newTripFixture(2, fixture.garages[0], fixtureRest, tt.modify)
			row := trip.insert(ctx, tx)
			if tt.state == "" {
				insertedID(t, row)
				return
			}
			var id int64
			checkConstraint(t, row.Scan(&id), tt.state, tt.constraint)
		})
	}
}

func testTripExclusions(t *testing.T, pool *pgxpool.Pool, fixture schemaFixtures) {
	for _, tt := range []struct {
		name, constraint string
		delay            time.Duration
		driver, vehicle  int
		release          bool
	}{
		{name: "driver overlap", constraint: "trips_driver_busy", delay: time.Hour, vehicle: 1},
		{name: "vehicle overlap", constraint: "trips_vehicle_busy", delay: time.Hour, driver: 1},
		{name: "rest one minute short", constraint: "trips_driver_busy", delay: 10*time.Hour - time.Minute, vehicle: 1},
		{name: "exact rest boundary", delay: 10 * time.Hour, vehicle: 1},
		{name: "vehicle available upon arrival", delay: 2 * time.Hour, driver: 1},
		{name: "distinct resources overlap", delay: time.Hour, driver: 1, vehicle: 1},
		{name: "release frees both resources", delay: time.Hour, release: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, tx := beginSchemaTest(t, pool)
			base := newTripFixture(1, fixture.garages[0], fixtureRest, nil)
			base.driver, base.vehicle = &fixture.drivers[0], &fixture.vehicles[0]
			id := insertedID(t, base.insert(ctx, tx))
			if tt.release {
				if _, err := tx.Exec(ctx, "UPDATE trips SET driver_id = NULL, vehicle_id = NULL WHERE id = $1", id); err != nil {
					t.Fatal(err)
				}
			}
			candidate := newTripFixture(2, fixture.garages[0], fixtureRest, func(trip *tripFixture) {
				trip.departure = trip.departure.Add(tt.delay)
				trip.arrival = trip.arrival.Add(tt.delay)
				trip.driver, trip.vehicle = &fixture.drivers[tt.driver], &fixture.vehicles[tt.vehicle]
			})

			row := candidate.insert(ctx, tx)
			if tt.constraint == "" {
				insertedID(t, row)
				return
			}
			checkConstraint(t, row.Scan(&id), "23P01", tt.constraint)
		})
	}
}

func beginSchemaTest(t *testing.T, pool *pgxpool.Pool) (context.Context, pgx.Tx) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tx.Rollback(ctx); err != nil {
			t.Error(err)
		}
	})
	return ctx, tx
}

func testConcurrentAllocation(t *testing.T, pool *pgxpool.Pool, fixture schemaFixtures) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	firstTrip := insertedID(t, newTripFixture(1, fixture.garages[0], fixtureRest, nil).insert(ctx, pool))
	secondTrip := insertedID(t, newTripFixture(2, fixture.garages[0], fixtureRest, nil).insert(ctx, pool))
	first, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	second, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()
	tx, err := first.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		_ = tx.Rollback(cleanup)
	}()
	const allocate = "UPDATE trips SET driver_id = $2, vehicle_id = $3 WHERE id = $1"
	if _, err := tx.Exec(ctx, allocate, firstTrip, fixture.drivers[0], fixture.vehicles[0]); err != nil {
		t.Fatal(err)
	}

	firstPID, secondPID := first.Conn().PgConn().PID(), second.Conn().PgConn().PID()
	done := make(chan struct{})
	var allocationErr error
	go func() {
		defer close(done)
		_, allocationErr = second.Exec(ctx, allocate, secondTrip, fixture.drivers[0], fixture.vehicles[1])
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Confirm the second write is waiting in PostgreSQL before committing the first.
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		err := pool.QueryRow(ctx, "SELECT $1::integer = ANY(pg_blocking_pids($2::integer))",
			int32(firstPID), int32(secondPID)).Scan(&blocked)
		if err != nil {
			t.Fatalf("wait for contention: %v", err)
		}
		if blocked {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("competing update did not block before timeout")
		}
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
	checkConstraint(t, allocationErr, "23P01", "trips_driver_busy")

	var valid bool
	err = pool.QueryRow(ctx, `
		SELECT count(*) = 2
			AND count(*) FILTER (WHERE id = $1 AND driver_id = $3 AND vehicle_id = $4) = 1
			AND count(*) FILTER (WHERE id = $2 AND driver_id IS NULL AND vehicle_id IS NULL) = 1
		FROM trips WHERE id IN ($1, $2)`, firstTrip, secondTrip, fixture.drivers[0], fixture.vehicles[0]).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("expected only the first trip to retain the allocation, valid=%t, error=%v", valid, err)
	}
}
