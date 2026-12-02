package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"trip-scheduler/internal/trip"
)

type Store struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

type SyncResult struct {
	TripID            int64
	Applied           bool
	AllocationRemoved bool
}

const syncTripSQL = `
INSERT INTO trips (
	external_id, garage_id, line_code, origin_code, destination_code,
	departure_at, arrival_at, rest_until, status, source_updated_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (external_id) DO UPDATE SET
	garage_id = EXCLUDED.garage_id,
	line_code = EXCLUDED.line_code,
	origin_code = EXCLUDED.origin_code,
	destination_code = EXCLUDED.destination_code,
	departure_at = EXCLUDED.departure_at,
	arrival_at = EXCLUDED.arrival_at,
	rest_until = EXCLUDED.rest_until,
	status = EXCLUDED.status,
	source_updated_at = EXCLUDED.source_updated_at,
	driver_id = CASE WHEN EXCLUDED.status = 'cancelled' THEN NULL ELSE trips.driver_id END,
	vehicle_id = CASE WHEN EXCLUDED.status = 'cancelled' THEN NULL ELSE trips.vehicle_id END
WHERE trips.source_updated_at < EXCLUDED.source_updated_at
RETURNING id
`

const rescheduleWithoutAllocationSQL = `
WITH previous AS MATERIALIZED (
	SELECT id, driver_id IS NOT NULL AS had_allocation
	FROM trips
	WHERE external_id = $1 AND source_updated_at < $10
	FOR UPDATE
)
UPDATE trips AS t SET
	garage_id = $2, line_code = $3, origin_code = $4, destination_code = $5,
	departure_at = $6, arrival_at = $7, rest_until = $8, status = $9,
	source_updated_at = $10, driver_id = NULL, vehicle_id = NULL
FROM previous
WHERE t.id = previous.id
RETURNING t.id, previous.had_allocation
`

func (s *Store) SyncTrip(ctx context.Context, input trip.SyncTrip) (SyncResult, error) {
	var releaseAllocation, retriedDeadlock bool
	args := []any{input.ExternalID, input.GarageID, input.LineCode, input.OriginCode,
		input.DestinationCode, input.DepartureAt, input.ArrivalAt, input.RestUntil,
		input.Status, input.SourceUpdatedAt}
	// Each attempt runs in autocommit. A failed statement is rolled back
	// before retrying, and the version guard is evaluated on every attempt.
	for {
		if err := ctx.Err(); err != nil {
			return SyncResult{}, err
		}
		result := SyncResult{Applied: true}
		var err error
		if releaseAllocation {
			// Read the pre-update allocation under the same lock as the update.
			err = s.pool.QueryRow(ctx, rescheduleWithoutAllocationSQL, args...).Scan(&result.TripID, &result.AllocationRemoved)
		} else {
			err = s.pool.QueryRow(ctx, syncTripSQL, args...).Scan(&result.TripID)
		}
		if err == nil {
			return result, nil
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return SyncResult{}, nil
		}

		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) {
			return SyncResult{}, err
		}
		switch {
		case pgErr.Code == "23P01" &&
			(pgErr.ConstraintName == "trips_driver_busy" || pgErr.ConstraintName == "trips_vehicle_busy") &&
			input.Status == trip.StatusScheduled && !releaseAllocation:
			releaseAllocation = true
		case pgErr.Code == "40P01" && !retriedDeadlock:
			retriedDeadlock = true
		default:
			return SyncResult{}, err
		}
	}
}
