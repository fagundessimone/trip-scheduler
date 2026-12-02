package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"trip-scheduler/internal/trip"
)

func (s *Store) CancelTrip(ctx context.Context, tripID int64) error {
	var id int64
	err := s.pool.QueryRow(ctx, `
		UPDATE trips
		SET status = 'cancelled', driver_id = NULL, vehicle_id = NULL
		WHERE id = $1
		RETURNING id`, tripID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return trip.ErrTripNotFound
	}
	return err
}
