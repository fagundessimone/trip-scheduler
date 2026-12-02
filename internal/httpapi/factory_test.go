package httpapi_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const fixtureRest = 8 * time.Hour

type garageFixture struct {
	code, name string
}

func newGarageFixture(number uint16, modify func(*garageFixture)) garageFixture {
	garage := garageFixture{code: fmt.Sprintf("G%05d", number), name: fmt.Sprintf("Garage %d", number)}
	if modify != nil {
		modify(&garage)
	}
	return garage
}

func (garage garageFixture) insert(ctx context.Context, pool *pgxpool.Pool) pgx.Row {
	return pool.QueryRow(ctx, "INSERT INTO garages (code, name) VALUES ($1, $2) RETURNING id", garage.code, garage.name)
}

type driverFixture struct {
	registration int
	name         string
	garage       int64
}

func newDriverFixture(number uint16, garage int64, modify func(*driverFixture)) driverFixture {
	driver := driverFixture{registration: 50000 + int(number), name: fmt.Sprintf("Driver %d", number), garage: garage}
	if modify != nil {
		modify(&driver)
	}
	return driver
}

func (driver driverFixture) insert(ctx context.Context, pool *pgxpool.Pool) pgx.Row {
	return pool.QueryRow(ctx, "INSERT INTO drivers (registration, name, garage_id) VALUES ($1, $2, $3) RETURNING id",
		driver.registration, driver.name, driver.garage)
}

type vehicleFixture struct {
	prefix string
	garage int64
}

func newVehicleFixture(number uint16, garage int64, modify func(*vehicleFixture)) vehicleFixture {
	vehicle := vehicleFixture{prefix: fmt.Sprintf("F%05d", number), garage: garage}
	if modify != nil {
		modify(&vehicle)
	}
	return vehicle
}

func (vehicle vehicleFixture) insert(ctx context.Context, pool *pgxpool.Pool) pgx.Row {
	return pool.QueryRow(ctx, "INSERT INTO vehicles (prefix, garage_id) VALUES ($1, $2) RETURNING id",
		vehicle.prefix, vehicle.garage)
}

type tripFixture struct {
	externalID, line, origin, destination, status  string
	garage                                         int64
	departure, arrival, restUntil, sourceUpdatedAt time.Time
	driver, vehicle                                *int64
}

func newTripFixture(number uint16, garage int64, rest time.Duration, modify func(*tripFixture)) tripFixture {
	departure := time.Date(2026, time.December, 1, 20, 0, 0, 0, time.UTC)
	trip := tripFixture{
		externalID: fmt.Sprintf("FIX%05d", number), garage: garage,
		line: "L1", origin: "CBA", destination: "GYN", status: "scheduled",
		departure: departure, arrival: departure.Add(2 * time.Hour), sourceUpdatedAt: departure.Add(-time.Hour),
	}
	if modify != nil {
		modify(&trip)
	}
	if trip.restUntil.IsZero() {
		trip.restUntil = trip.arrival.Add(rest)
	}
	return trip
}

func (trip tripFixture) insert(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) pgx.Row {
	return db.QueryRow(ctx, `INSERT INTO trips (external_id, garage_id, line_code, origin_code, destination_code,
		departure_at, arrival_at, rest_until, status, source_updated_at, driver_id, vehicle_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id`,
		trip.externalID, trip.garage, trip.line, trip.origin, trip.destination, trip.departure, trip.arrival,
		trip.restUntil, trip.status, trip.sourceUpdatedAt, trip.driver, trip.vehicle)
}

func insertedID(t testing.TB, row pgx.Row) int64 {
	t.Helper()
	var id int64
	if err := row.Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestFixturePersistence(t *testing.T) {
	pool, provider := openSchemaTestDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	applied, err := provider.UpTo(ctx, schemaVersion)
	checkMigrations(t, applied, err, schemaVersion)
	fixture := insertSchemaFixtures(t, pool)

	otherGarage := insertedID(t, newGarageFixture(65535, nil).insert(ctx, pool))
	driver := insertedID(t, newDriverFixture(65535, otherGarage, nil).insert(ctx, pool))
	vehicle := insertedID(t, newVehicleFixture(65535, otherGarage, nil).insert(ctx, pool))
	departure := time.Date(2026, time.December, 6, 21, 0, 0, 0, time.UTC)
	pending := newTripFixture(1, fixture.garages[0], fixtureRest, nil)
	allocated := newTripFixture(2, otherGarage, 5*time.Hour, func(trip *tripFixture) {
		trip.departure, trip.arrival = departure, departure.Add(time.Hour)
		trip.sourceUpdatedAt = departure.Add(-2 * time.Hour)
		trip.driver, trip.vehicle = &driver, &vehicle
	})
	cancelled := newTripFixture(65535, otherGarage, 0, func(trip *tripFixture) { trip.status = "cancelled" })
	insertedID(t, pending.insert(ctx, pool))
	allocatedID := insertedID(t, allocated.insert(ctx, pool))
	insertedID(t, cancelled.insert(ctx, pool))

	var dep, arrival, rest, updated time.Time
	if err := pool.QueryRow(ctx, `SELECT departure_at, arrival_at, rest_until, source_updated_at
		FROM trips WHERE id = $1 AND driver_id = $2 AND vehicle_id = $3`, allocatedID, driver, vehicle).
		Scan(&dep, &arrival, &rest, &updated); err != nil {
		t.Fatal(err)
	}
	if !dep.Equal(departure) || !arrival.Equal(departure.Add(time.Hour)) ||
		!rest.Equal(departure.Add(6*time.Hour)) || !updated.Equal(departure.Add(-2*time.Hour)) {
		t.Fatalf("unexpected persisted times: departure=%s arrival=%s rest=%s updated=%s", dep, arrival, rest, updated)
	}
	checkTripSituations(t, ctx, pool, 1, 1, 1)

	invalid := newTripFixture(4, otherGarage, 0, func(trip *tripFixture) {
		trip.restUntil = trip.arrival.Add(-time.Minute)
	})
	var id int64
	checkConstraint(t, invalid.insert(ctx, pool).Scan(&id), "23514", "trips_rest_after_arrival")
}
