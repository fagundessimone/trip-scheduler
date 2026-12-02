package httpapi

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"trip-scheduler/internal/export"
)

func (api *router) exportSchedule(ping func(context.Context) error, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		schedule, ok := api.loadDailySchedule(w, r, ping, logger)
		if !ok {
			return
		}
		entries := make([]export.Entry, 0, len(schedule.entries))
		for _, entry := range schedule.entries {
			origin, destination, err := scheduleLocations(api.referenceData, entry)
			if err != nil {
				logger.ErrorContext(r.Context(), "export timezone lookup failed", "garage", schedule.code, "error", err)
				writeError(w, http.StatusInternalServerError, "internal_error")
				return
			}
			entries = append(entries, export.Entry{
				Trip: entry, OriginLocation: origin, DestinationLocation: destination,
			})
		}
		body, err := export.Generate(schedule.code, schedule.date, time.Now().UTC(), entries)
		if err != nil {
			logger.ErrorContext(r.Context(), "export generation failed", "garage", schedule.code, "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if r.Context().Err() != nil {
			return
		}
		filename := schedule.code + "_" + strings.ReplaceAll(schedule.date, "-", "") + ".txt"
		w.Header().Set("Content-Type", "text/plain; charset=us-ascii")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}
}
