package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"trip-scheduler/internal/trip"
)

const (
	maxSyncBody  = 5 << 20
	maxSyncTrips = 1000
)

var syncTimestamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

type syncRequest struct {
	Trips []json.RawMessage `json:"trips"`
}

type syncTripRequest struct {
	ExternalID  string `json:"external_id"`
	GarageCode  string `json:"garage_code"`
	LineCode    string `json:"line_code"`
	Origin      string `json:"origin"`
	Destination string `json:"destination"`
	Departure   string `json:"departure"`
	Arrival     string `json:"arrival"`
	Status      string `json:"status"`
	UpdatedAt   string `json:"updated_at"`
}

type syncItemResult struct {
	Index             int    `json:"index"`
	ExternalID        string `json:"external_id,omitempty"`
	Result            string `json:"result"`
	TripID            *int64 `json:"trip_id,omitempty"`
	Error             string `json:"error,omitempty"`
	AllocationRemoved bool   `json:"allocation_removed,omitempty"`
}

type syncResponse struct {
	Received int              `json:"received"`
	Applied  int              `json:"applied"`
	Ignored  int              `json:"ignored"`
	Failed   int              `json:"failed"`
	Results  []syncItemResult `json:"results"`
}

func (api *router) syncTrips(ping func(context.Context) error, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx := r.Context()
		if r.ContentLength > maxSyncBody {
			writeError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSyncBody))
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE")
			return
		}

		var batch syncRequest
		if err != nil || json.Unmarshal(body, &batch) != nil || batch.Trips == nil {
			writeError(w, http.StatusBadRequest, "INVALID_SYNC_REQUEST")
			return
		}
		if len(batch.Trips) > maxSyncTrips {
			writeError(w, http.StatusBadRequest, "TOO_MANY_TRIPS")
			return
		}

		response := syncResponse{Received: len(batch.Trips), Results: make([]syncItemResult, 0, len(batch.Trips))}
		defer func() {
			logger.InfoContext(ctx, "trip sync batch processed", "received", response.Received,
				"applied", response.Applied, "ignored", response.Ignored, "failed", response.Failed,
				"duration", time.Since(start))
		}()

		for i, item := range batch.Trips {
			if ctx.Err() != nil {
				return
			}

			var input syncTripRequest
			decodeErr := json.Unmarshal(item, &input)
			result := syncItemResult{Index: i, Result: "failed"}
			if isSyncASCII(input.ExternalID, 12) {
				result.ExternalID = input.ExternalID
			}
			if decodeErr != nil {
				result.Error = "estrutura da viagem inválida"
				response.Failed++
				response.Results = append(response.Results, result)
				continue
			}
			validated, err := api.validateSyncTrip(input)
			if err != nil {
				result.Error = err.Error()
				response.Failed++
				response.Results = append(response.Results, result)
				continue
			}

			saved, err := api.trips.SyncTrip(ctx, validated)
			if ctx.Err() != nil {
				return
			}
			switch {
			case err != nil:
				response.Failed++
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) {
					logger.ErrorContext(ctx, "trip sync persistence failed", "index", i,
						"sqlstate", pgErr.Code, "constraint", pgErr.ConstraintName)
					if pgErr.Code == "42P01" || pgErr.Code == "42501" {
						writeError(w, http.StatusInternalServerError, "SYNC_UNAVAILABLE")
						return
					}
				} else {
					logger.ErrorContext(ctx, "trip sync persistence failed", "index", i, "type", fmt.Sprintf("%T", err))
				}
				if !databaseAvailable(ctx, ping) {
					if ctx.Err() == nil {
						writeError(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
					}
					return
				}
				result.Error = "falha ao persistir viagem"
			case !saved.Applied:
				result.Result = "ignored_stale"
				response.Ignored++
			default:
				result.Result = "applied"
				result.TripID = &saved.TripID
				result.AllocationRemoved = saved.AllocationRemoved
				response.Applied++
				if saved.AllocationRemoved {
					logger.InfoContext(ctx, "trip sync released allocation after conflict", "trip_id", saved.TripID)
				}
			}
			response.Results = append(response.Results, result)
		}
		if ctx.Err() == nil {
			writeJSON(w, http.StatusOK, response)
		}
	}
}

func (api *router) validateSyncTrip(input syncTripRequest) (trip.SyncTrip, error) {
	if !isSyncASCII(input.ExternalID, 12) {
		return trip.SyncTrip{}, errors.New("external_id deve conter de 1 a 12 caracteres ASCII imprimíveis sem espaços")
	}
	if !isSyncASCII(input.LineCode, 6) {
		return trip.SyncTrip{}, errors.New("line_code deve conter de 1 a 6 caracteres ASCII imprimíveis sem espaços")
	}
	garage, ok := api.referenceData.Garage(input.GarageCode)
	if !ok {
		return trip.SyncTrip{}, errors.New("garagem desconhecida ou ausente")
	}
	origin, ok := api.referenceData.Terminal(input.Origin)
	if len(input.Origin) != 3 || !isSyncASCII(input.Origin, 3) {
		return trip.SyncTrip{}, errors.New("origin deve identificar um terminal")
	}
	if !ok {
		return trip.SyncTrip{}, fmt.Errorf("terminal de origem desconhecido: %s", input.Origin)
	}
	destination, ok := api.referenceData.Terminal(input.Destination)
	if len(input.Destination) != 3 || !isSyncASCII(input.Destination, 3) {
		return trip.SyncTrip{}, errors.New("destination deve identificar um terminal")
	}
	if !ok {
		return trip.SyncTrip{}, fmt.Errorf("terminal de destino desconhecido: %s", input.Destination)
	}
	if input.Status != trip.StatusScheduled && input.Status != trip.StatusCancelled {
		return trip.SyncTrip{}, errors.New("status deve ser scheduled ou cancelled")
	}

	departure, err := trip.ParseLocal(input.Departure, origin.Location)
	if err != nil {
		return trip.SyncTrip{}, fmt.Errorf("departure inválido: %w", err)
	}
	arrival, err := trip.ParseLocal(input.Arrival, destination.Location)
	if err != nil {
		return trip.SyncTrip{}, fmt.Errorf("arrival inválido: %w", err)
	}
	if err := trip.ValidateTripTimes(departure, arrival); err != nil {
		return trip.SyncTrip{}, errors.New("arrival deve ser posterior a departure")
	}
	restUntil, err := trip.CalculateRestUntil(arrival, api.minimumRest)
	if err != nil {
		return trip.SyncTrip{}, err
	}

	updatedAt, err := time.Parse(time.RFC3339, input.UpdatedAt)
	if err != nil || updatedAt.Year() == 0 || !syncTimestamp.MatchString(input.UpdatedAt) {
		return trip.SyncTrip{}, errors.New("updated_at deve ser um timestamp RFC3339 válido")
	}
	return trip.SyncTrip{
		ExternalID: input.ExternalID, GarageID: garage.ID, LineCode: input.LineCode,
		OriginCode: origin.Code, DestinationCode: destination.Code, Status: input.Status,
		DepartureAt: departure, ArrivalAt: arrival, RestUntil: restUntil,
		SourceUpdatedAt: updatedAt.UTC().Truncate(time.Microsecond),
	}, nil
}

func isSyncASCII(value string, limit int) bool {
	if len(value) == 0 || len(value) > limit {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x21 || value[i] > 0x7e {
			return false
		}
	}
	return true
}
