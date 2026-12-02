package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"trip-scheduler/internal/trip"
)

func (s *Store) AllocateTrip(ctx context.Context, tripID int64, registration int32, prefix string) (deadlockRetried bool, err error) {
	for {
		if err := ctx.Err(); err != nil {
			return deadlockRetried, err
		}
		err := s.allocateOnce(ctx, tripID, registration, prefix)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) {
			return deadlockRetried, err
		}
		if pgErr.Code == "40P01" && !deadlockRetried {
			deadlockRetried = true
			continue
		}
		if pgErr.Code == "23P01" {
			switch pgErr.ConstraintName {
			case "trips_driver_busy":
				return deadlockRetried, trip.ErrDriverUnavailable
			case "trips_vehicle_busy":
				return deadlockRetried, trip.ErrVehicleUnavailable
			}
		}
		return deadlockRetried, err
	}
}

func (s *Store) allocateOnce(ctx context.Context, tripID int64, registration int32, prefix string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		// Keep rollback possible even if the client has already disconnected.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	if err := allocateTrip(ctx, tx, tripID, registration, prefix); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func allocateTrip(ctx context.Context, tx pgx.Tx, tripID int64, registration int32, prefix string) error {
	var status string
	err := tx.QueryRow(ctx, "SELECT status FROM trips WHERE id = $1 FOR UPDATE", tripID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return trip.ErrTripNotFound
	}
	if err != nil {
		return err
	}
	if status == trip.StatusCancelled {
		return trip.ErrTripCancelled
	}

	var driverID, vehicleID int64
	err = tx.QueryRow(ctx, "SELECT id FROM drivers WHERE registration = $1", registration).Scan(&driverID)
	if errors.Is(err, pgx.ErrNoRows) {
		return trip.ErrDriverNotFound
	}
	if err != nil {
		return err
	}
	err = tx.QueryRow(ctx, "SELECT id FROM vehicles WHERE prefix = $1", prefix).Scan(&vehicleID)
	if errors.Is(err, pgx.ErrNoRows) {
		return trip.ErrVehicleNotFound
	}
	if err != nil {
		return err
	}

	// Identity IDs are positive. The sign separates the bigint lock namespaces.
	if driverID <= 0 || vehicleID <= 0 {
		return errors.New("resource IDs must be positive for advisory locks")
	}
	const lock = "SELECT pg_advisory_xact_lock($1::bigint)"
	if _, err := tx.Exec(ctx, lock, driverID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, lock, -vehicleID); err != nil {
		return err
	}
	updated, err := tx.Exec(ctx, "UPDATE trips SET driver_id = $2, vehicle_id = $3 WHERE id = $1", tripID, driverID, vehicleID)
	if err != nil {
		return err
	}
	if updated.RowsAffected() != 1 {
		return errors.New("allocation did not update exactly one trip")
	}
	return nil
}
