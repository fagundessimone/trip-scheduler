package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgconn"

	"trip-scheduler/internal/trip"
)

func (api *router) cancelTrip(ping func(context.Context) error, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseTripID(w, r)
		if !ok {
			return
		}

		ctx := r.Context()
		err := api.trips.CancelTrip(ctx, id)
		if ctx.Err() != nil {
			return
		}
		switch {
		case err == nil:
			logger.InfoContext(ctx, "trip cancelled", "trip_id", id)
			writeJSON(w, http.StatusOK, struct {
				TripID int64  `json:"trip_id"`
				Status string `json:"status"`
			}{TripID: id, Status: trip.StatusCancelled})
		case errors.Is(err, trip.ErrTripNotFound):
			writeErrorMessage(w, http.StatusNotFound, "trip_not_found", "viagem não encontrada")
		default:
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) {
				logger.ErrorContext(ctx, "trip cancellation failed", "trip_id", id, "sqlstate", pgErr.Code, "constraint", pgErr.ConstraintName)
			} else {
				logger.ErrorContext(ctx, "trip cancellation failed", "trip_id", id)
			}
			available := databaseAvailable(ctx, ping)
			if ctx.Err() != nil {
				return
			}
			if !available {
				writeError(w, http.StatusServiceUnavailable, "database_unavailable")
				return
			}
			writeError(w, http.StatusInternalServerError, "internal_error")
		}
	}
}
