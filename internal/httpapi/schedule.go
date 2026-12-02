package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"trip-scheduler/internal/store"
	"trip-scheduler/internal/trip"
)

type dailyScheduleResponse struct {
	GarageCode string         `json:"garage_code"`
	Date       string         `json:"date"`
	Trips      []scheduleTrip `json:"trips"`
}

type scheduleTrip struct {
	ID          int64               `json:"id"`
	ExternalID  string              `json:"external_id"`
	LineCode    string              `json:"line_code"`
	Origin      string              `json:"origin"`
	Destination string              `json:"destination"`
	Departure   string              `json:"departure"`
	Arrival     string              `json:"arrival"`
	Status      string              `json:"status"`
	Situation   string              `json:"situation"`
	Allocation  *scheduleAllocation `json:"allocation"`
}

type scheduleAllocation struct {
	DriverRegistration int32  `json:"driver_registration"`
	DriverName         string `json:"driver_name"`
	VehiclePrefix      string `json:"vehicle_prefix"`
}

func (api *router) dailySchedule(ping func(context.Context) error, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		schedule, ok := api.loadDailySchedule(w, r, ping, logger)
		if !ok {
			return
		}

		body, err := formatDailySchedule(api.referenceData, schedule.code, schedule.date, schedule.entries)
		if err != nil {
			logger.ErrorContext(r.Context(), "daily schedule formatting failed", "garage", schedule.code, "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		writeJSON(w, http.StatusOK, body)
	}
}

type dailyScheduleData struct {
	code, date string
	entries    []trip.ScheduleEntry
}

func (api *router) loadDailySchedule(w http.ResponseWriter, r *http.Request, ping func(context.Context) error, logger *slog.Logger) (dailyScheduleData, bool) {
	code, date := r.PathValue("code"), r.URL.Query().Get("date")
	if !validReferenceCode(code) {
		writeErrorMessage(w, http.StatusBadRequest, "invalid_request", "código de garagem inválido")
		return dailyScheduleData{}, false
	}
	if err := trip.ValidateScheduleDate(date); err != nil {
		writeErrorMessage(w, http.StatusBadRequest, "invalid_request", "date deve ser uma data no formato AAAA-MM-DD")
		return dailyScheduleData{}, false
	}
	garage, ok := api.referenceData.Garage(code)
	if !ok {
		writeErrorMessage(w, http.StatusNotFound, "garage_not_found", "garagem não encontrada")
		return dailyScheduleData{}, false
	}

	ctx := r.Context()
	entries, err := api.trips.DailySchedule(ctx, garage.ID, date)
	if ctx.Err() != nil {
		return dailyScheduleData{}, false
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			logger.ErrorContext(ctx, "daily schedule query failed", "garage", code, "sqlstate", pgErr.Code)
		} else {
			logger.ErrorContext(ctx, "daily schedule query failed", "garage", code)
		}
		available := databaseAvailable(ctx, ping)
		if ctx.Err() != nil {
			return dailyScheduleData{}, false
		}
		if !available {
			writeError(w, http.StatusServiceUnavailable, "database_unavailable")
		} else {
			writeError(w, http.StatusInternalServerError, "internal_error")
		}
		return dailyScheduleData{}, false
	}
	return dailyScheduleData{code: code, date: date, entries: entries}, true
}

func scheduleLocations(reference store.ReferenceData, entry trip.ScheduleEntry) (*time.Location, *time.Location, error) {
	origin, okOrigin := reference.Terminal(entry.OriginCode)
	destination, okDestination := reference.Terminal(entry.DestinationCode)
	if !okOrigin || !okDestination {
		return nil, nil, fmt.Errorf("trip %d has a terminal missing from reference data", entry.ID)
	}
	if origin.Timezone != entry.OriginTimezone || destination.Timezone != entry.DestinationTimezone {
		return nil, nil, fmt.Errorf("trip %d has a timezone that differs from reference data", entry.ID)
	}
	return origin.Location, destination.Location, nil
}

func formatDailySchedule(reference store.ReferenceData, code, date string, entries []trip.ScheduleEntry) (dailyScheduleResponse, error) {
	response := dailyScheduleResponse{GarageCode: code, Date: date, Trips: make([]scheduleTrip, 0, len(entries))}
	for _, entry := range entries {
		origin, destination, err := scheduleLocations(reference, entry)
		if err != nil {
			return dailyScheduleResponse{}, err
		}
		departure, err := trip.FormatLocal(entry.DepartureAt, origin)
		if err != nil {
			return dailyScheduleResponse{}, fmt.Errorf("format departure for trip %d: %w", entry.ID, err)
		}
		arrival, err := trip.FormatLocal(entry.ArrivalAt, destination)
		if err != nil {
			return dailyScheduleResponse{}, fmt.Errorf("format arrival for trip %d: %w", entry.ID, err)
		}
		item := scheduleTrip{
			ID: entry.ID, ExternalID: entry.ExternalID, LineCode: entry.LineCode,
			Origin: entry.OriginCode, Destination: entry.DestinationCode, Departure: departure, Arrival: arrival,
			Status: entry.Status, Situation: entry.Situation(),
		}
		if allocation := entry.Allocation; allocation != nil {
			item.Allocation = &scheduleAllocation{
				DriverRegistration: allocation.DriverRegistration,
				DriverName:         allocation.DriverName,
				VehiclePrefix:      allocation.VehiclePrefix,
			}
		}
		response.Trips = append(response.Trips, item)
	}
	return response, nil
}
