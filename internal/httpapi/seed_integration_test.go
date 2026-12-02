package httpapi_test

import (
	"context"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/jackc/pgx/v5/pgxpool"
)

const seedVersion = 2

func TestSeedMigrations(t *testing.T) {
	pool, provider := openSchemaTestDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()

	applied, err := provider.Up(ctx)
	checkMigrations(t, applied, err, schemaVersion, seedVersion)
	checkSeedCounts(t, ctx, pool, [5]int{3, 6, 30, 20, 60})
	t.Run("demonstration data", func(t *testing.T) {
		checkTripSituations(t, ctx, pool, 20, 30, 10)
		checkSeedReferenceData(t, ctx, pool)
		checkSeedTripScenarios(t, ctx, pool)
		checkReferenceTrip(t, ctx, pool)
	})

	repeated, err := provider.Up(ctx)
	checkMigrations(t, repeated, err)
	checkSeedCounts(t, ctx, pool, [5]int{3, 6, 30, 20, 60})

	t.Run("rollback rejects operational references", func(t *testing.T) {
		garageID := insertedID(t, pool.QueryRow(ctx, "SELECT id FROM garages WHERE code = 'GAR01'"))
		id := insertedID(t, newDriverFixture(1, garageID, nil).insert(ctx, pool))
		defer deleteTestRow(t, pool, "DELETE FROM drivers WHERE id = $1", id)

		_, err := provider.DownTo(ctx, schemaVersion)
		checkConstraint(t, err, "23503", "drivers_garage_fkey")
		checkSeedCounts(t, ctx, pool, [5]int{3, 6, 31, 20, 60})
	})

	operationalGarage := newGarageFixture(1, func(garage *garageFixture) { garage.code = "OPS01" })
	operationalGarageID := insertedID(t, operationalGarage.insert(ctx, pool))
	rolledBack, err := provider.DownTo(ctx, schemaVersion)
	checkMigrations(t, rolledBack, err, seedVersion)
	checkSchemaObjects(t, ctx, pool)
	checkSeedCounts(t, ctx, pool, [5]int{1, 0, 0, 0, 0})
	checkNames(t, ctx, pool, "SELECT code FROM garages", operationalGarage.code)

	t.Run("up rejects existing natural keys atomically", func(t *testing.T) {
		vehicle := newVehicleFixture(1, operationalGarageID, func(vehicle *vehicleFixture) { vehicle.prefix = "40512" })
		id := insertedID(t, vehicle.insert(ctx, pool))
		defer deleteTestRow(t, pool, "DELETE FROM vehicles WHERE id = $1", id)

		_, err := provider.Up(ctx)
		checkConstraint(t, err, "23505", "vehicles_prefix_key")
		checkSeedCounts(t, ctx, pool, [5]int{1, 0, 0, 1, 0})
		var garageID int64
		if err := pool.QueryRow(ctx, "SELECT garage_id FROM vehicles WHERE id = $1 AND prefix = $2", id, vehicle.prefix).
			Scan(&garageID); err != nil || garageID != operationalGarageID {
			t.Fatalf("operational vehicle after failed migration: garage=%d, error=%v", garageID, err)
		}
	})

	applied, err = provider.Up(ctx)
	checkMigrations(t, applied, err, seedVersion)
	checkSeedCounts(t, ctx, pool, [5]int{4, 6, 30, 20, 60})
	checkTripSituations(t, ctx, pool, 20, 30, 10)
}

func deleteTestRow(t *testing.T, pool *pgxpool.Pool, query string, id int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tag, err := pool.Exec(ctx, query, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Errorf("clean up operational row %d: %v, error=%v", id, tag, err)
	}
}

func checkSeedCounts(t *testing.T, ctx context.Context, pool *pgxpool.Pool, want [5]int) {
	t.Helper()
	var got [5]int
	err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM garages), (SELECT count(*) FROM terminals),
		(SELECT count(*) FROM drivers), (SELECT count(*) FROM vehicles), (SELECT count(*) FROM trips)`).
		Scan(&got[0], &got[1], &got[2], &got[3], &got[4])
	if err != nil || got != want {
		t.Fatalf("counts for garages, terminals, drivers, vehicles, trips: got %v, want %v, error=%v", got, want, err)
	}
}

func checkTripSituations(t *testing.T, ctx context.Context, pool *pgxpool.Pool, allocated, pending, cancelled int) {
	t.Helper()
	var got [4]int
	err := pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE status = 'scheduled' AND driver_id IS NOT NULL AND vehicle_id IS NOT NULL),
		count(*) FILTER (WHERE status = 'scheduled' AND driver_id IS NULL AND vehicle_id IS NULL),
		count(*) FILTER (WHERE status = 'cancelled' AND driver_id IS NULL AND vehicle_id IS NULL),
		count(*) FROM trips`).Scan(&got[0], &got[1], &got[2], &got[3])
	want := [4]int{allocated, pending, cancelled, allocated + pending + cancelled}
	if err != nil || got != want {
		t.Fatalf("trip counts for allocated, pending, cancelled without allocation, total: got %v, want %v, error=%v", got, want, err)
	}
}

func checkSeedReferenceData(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	checkNames(t, ctx, pool, "SELECT code || ':' || name FROM garages",
		"GAR01:Garagem Centro-Oeste", "GAR02:Garagem Norte", "GAR03:Garagem Nordeste")
	checkNames(t, ctx, pool, "SELECT code || ':' || city || ':' || timezone FROM terminals",
		"BSB:Brasília:America/Sao_Paulo", "GYN:Goiânia:America/Sao_Paulo", "FOR:Fortaleza:America/Fortaleza",
		"CBA:Cuiabá:America/Cuiaba", "PVH:Porto Velho:America/Porto_Velho", "MAO:Manaus:America/Manaus")
	rows, err := pool.Query(ctx, "SELECT code, timezone FROM terminals")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var code, timezone string
		if err := rows.Scan(&code, &timezone); err != nil {
			t.Fatal(err)
		}
		if _, err := time.LoadLocation(timezone); err != nil {
			t.Errorf("terminal %s has invalid IANA timezone %q: %v", code, timezone, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func checkSeedTripScenarios(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	var differentZone, overnight, differentUTCDate, outOfWeek, unexpectedRest bool
	err := pool.QueryRow(ctx, `SELECT
		bool_or(o.timezone <> d.timezone),
		bool_or((t.departure_at AT TIME ZONE o.timezone)::date <> (t.arrival_at AT TIME ZONE d.timezone)::date),
		bool_or((t.departure_at AT TIME ZONE o.timezone)::date <> (t.departure_at AT TIME ZONE 'UTC')::date),
		bool_or((t.departure_at AT TIME ZONE o.timezone)::date NOT BETWEEN DATE '2026-12-01' AND DATE '2026-12-07'),
		bool_or(t.rest_until <> t.arrival_at + INTERVAL '8 hours')
	FROM trips t JOIN terminals o ON o.code = t.origin_code JOIN terminals d ON d.code = t.destination_code`).
		Scan(&differentZone, &overnight, &differentUTCDate, &outOfWeek, &unexpectedRest)
	if err != nil || !differentZone || !overnight || !differentUTCDate || outOfWeek || unexpectedRest {
		t.Fatalf("seed trip dates: cross-zone=%t overnight=%t UTC-date-differs=%t outside-week=%t wrong-rest=%t, error=%v",
			differentZone, overnight, differentUTCDate, outOfWeek, unexpectedRest, err)
	}

	var pendingOverlap, allocationConflict, driverReused bool
	err = pool.QueryRow(ctx, `SELECT
		EXISTS (SELECT FROM trips a JOIN trips b ON a.id < b.id AND a.garage_id = b.garage_id
			WHERE a.status = 'scheduled' AND b.status = 'scheduled' AND a.driver_id IS NULL AND b.driver_id IS NULL
				AND a.departure_at < b.arrival_at AND b.departure_at < a.arrival_at),
		EXISTS (SELECT FROM trips a JOIN trips b ON a.id < b.id
			WHERE (a.driver_id = b.driver_id AND a.departure_at < b.rest_until AND b.departure_at < a.rest_until)
				OR (a.vehicle_id = b.vehicle_id AND a.departure_at < b.arrival_at AND b.departure_at < a.arrival_at)),
		EXISTS (SELECT FROM trips WHERE driver_id IS NOT NULL GROUP BY driver_id HAVING count(*) > 1)`).
		Scan(&pendingOverlap, &allocationConflict, &driverReused)
	if err != nil || !pendingOverlap || allocationConflict || !driverReused {
		t.Fatalf("seed allocations: pending-overlap=%t conflict=%t driver-reused=%t, error=%v",
			pendingOverlap, allocationConflict, driverReused, err)
	}
}

func checkReferenceTrip(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	var id int64
	var departure, arrival, rest, updated time.Time
	err := pool.QueryRow(ctx, `SELECT t.id, t.departure_at, t.arrival_at, t.rest_until, t.source_updated_at
		FROM trips t JOIN garages g ON g.id = t.garage_id
		WHERE t.external_id = 'V20261201001' AND g.code = 'GAR01' AND t.line_code = 'L1020'
			AND t.origin_code = 'CBA' AND t.destination_code = 'GYN' AND t.status = 'scheduled'
			AND t.driver_id IS NULL AND t.vehicle_id IS NULL`).Scan(&id, &departure, &arrival, &rest, &updated)
	if err != nil {
		t.Fatal(err)
	}
	utc := time.Date(2026, time.December, 2, 0, 0, 0, 0, time.UTC)
	if !departure.Equal(utc) || !arrival.Equal(utc.Add(14*time.Hour)) || !rest.Equal(utc.Add(22*time.Hour)) ||
		!updated.Equal(time.Date(2026, time.November, 30, 14, 5, 0, 0, time.UTC)) {
		t.Fatalf("unexpected reference instants: departure=%s arrival=%s rest=%s updated=%s", departure, arrival, rest, updated)
	}

	ctx, tx := beginSchemaTest(t, pool)
	tag, err := tx.Exec(ctx, `UPDATE trips SET driver_id = d.id, vehicle_id = v.id
		FROM drivers d CROSS JOIN vehicles v
		WHERE trips.id = $1 AND d.registration = 12345 AND v.prefix = '40512'`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("reference allocation with driver 12345 and vehicle 40512 failed: %v, error=%v", tag, err)
	}
}
