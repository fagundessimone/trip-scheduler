package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"trip-scheduler/internal/store"
	"trip-scheduler/internal/trip"
)

func TestExportScheduleValidation(t *testing.T) {
	reference := store.NewReferenceData([]trip.Garage{{ID: 1, Code: "GAR01"}}, nil)
	handler := NewRouter(func(context.Context) error { return nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)), reference, nil, 0)
	for _, tt := range []struct {
		name, path, code string
		status           int
	}{
		{"missing date", "/garages/GAR01/export", "invalid_request", 400},
		{"invalid date", "/garages/GAR01/export?date=2026-02-29", "invalid_request", 400},
		{"malformed garage", "/garages/gar01/export?date=2026-12-01", "invalid_request", 400},
		{"unknown garage", "/garages/GAR99/export?date=2026-12-01", "garage_not_found", 404},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.path, nil))
			var body struct{ Error string }
			err := json.Unmarshal(w.Body.Bytes(), &body)
			if err != nil || w.Code != tt.status || body.Error != tt.code ||
				w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Content-Disposition") != "" {
				t.Fatalf("unexpected response: HTTP %d %s %+v, error=%v", w.Code, w.Body, w.Header(), err)
			}
		})
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/garages/GAR01/export", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("wrong method: got HTTP %d with Allow=%q", w.Code, w.Header().Get("Allow"))
	}
}
