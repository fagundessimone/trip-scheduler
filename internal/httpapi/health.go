package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

func health(ping func(context.Context) error, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		w.Header().Set("Cache-Control", "no-store")
		if err := ping(ctx); err != nil {
			logger.WarnContext(ctx, "database health check failed", "error", err)
			writeError(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Status string `json:"status"`
		}{Status: "ok"})
	}
}
