package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5/pgconn"

	"trip-scheduler/internal/trip"
)

const maxAllocationBody = 16 << 10

type allocationRequest struct {
	DriverRegistration string `json:"driver_registration"`
	VehiclePrefix      string `json:"vehicle_prefix"`
}

func (api *router) allocate(ping func(context.Context) error, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tripID, ok := parseTripID(w, r)
		if !ok {
			return
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAllocationBody))
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large")
			return
		}
		var input allocationRequest
		if err != nil || json.Unmarshal(body, &input) != nil {
			writeErrorMessage(w, http.StatusBadRequest, "invalid_request", "corpo deve conter um único objeto JSON")
			return
		}
		registration, err := strconv.ParseUint(input.DriverRegistration, 10, 32)
		if err != nil || len(input.DriverRegistration) > 8 || registration == 0 {
			writeErrorMessage(w, http.StatusBadRequest, "invalid_request", "driver_registration deve ter de 1 a 8 dígitos e representar um valor positivo")
			return
		}
		if !validReferenceCode(input.VehiclePrefix) {
			writeErrorMessage(w, http.StatusBadRequest, "invalid_request", "vehicle_prefix deve ter de 1 a 6 letras maiúsculas ou dígitos")
			return
		}

		ctx := r.Context()
		retried, err := api.trips.AllocateTrip(ctx, tripID, int32(registration), input.VehiclePrefix)
		if retried {
			logger.WarnContext(ctx, "trip allocation retried after deadlock", "trip_id", tripID, "sqlstate", "40P01")
		}
		if ctx.Err() != nil {
			return
		}
		switch {
		case err == nil:
			logger.InfoContext(ctx, "trip allocated", "trip_id", tripID)
			writeJSON(w, http.StatusOK, struct {
				TripID             int64  `json:"trip_id"`
				DriverRegistration string `json:"driver_registration"`
				VehiclePrefix      string `json:"vehicle_prefix"`
				Status             string `json:"status"`
			}{
				TripID: tripID, DriverRegistration: input.DriverRegistration, VehiclePrefix: input.VehiclePrefix,
				Status: "allocated",
			})
		case errors.Is(err, trip.ErrTripNotFound):
			writeErrorMessage(w, http.StatusNotFound, "trip_not_found", "viagem não encontrada")
		case errors.Is(err, trip.ErrTripCancelled):
			writeErrorMessage(w, http.StatusConflict, "trip_cancelled", "viagem cancelada")
		case errors.Is(err, trip.ErrDriverNotFound):
			writeErrorMessage(w, http.StatusUnprocessableEntity, "driver_not_found", "motorista não encontrado")
		case errors.Is(err, trip.ErrVehicleNotFound):
			writeErrorMessage(w, http.StatusUnprocessableEntity, "vehicle_not_found", "veículo não encontrado")
		case errors.Is(err, trip.ErrDriverUnavailable):
			logger.InfoContext(ctx, "trip allocation conflict", "trip_id", tripID, "resource", "driver")
			writeErrorMessage(w, http.StatusConflict, "driver_unavailable", "motorista indisponível por sobreposição de horários ou descanso insuficiente")
		case errors.Is(err, trip.ErrVehicleUnavailable):
			logger.InfoContext(ctx, "trip allocation conflict", "trip_id", tripID, "resource", "vehicle")
			writeErrorMessage(w, http.StatusConflict, "vehicle_unavailable", "veículo indisponível por sobreposição de horários")
		default:
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) {
				logger.ErrorContext(ctx, "trip allocation failed", "trip_id", tripID, "sqlstate", pgErr.Code, "constraint", pgErr.ConstraintName)
			} else {
				logger.ErrorContext(ctx, "trip allocation failed", "trip_id", tripID)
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
