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
)

func TestCancelRejectsInvalidID(t *testing.T) {
	router := NewRouter(func(context.Context) error { return nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)), store.ReferenceData{}, nil, 0)
	for _, id := range []string{"not-a-number", "-1", "0", "9223372036854775808"} {
		t.Run(id, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/trips/"+id+"/cancel", nil))
			var response struct{ Error string }
			err := json.Unmarshal(w.Body.Bytes(), &response)
			if w.Code != http.StatusBadRequest || err != nil || response.Error != "invalid_request" {
				t.Fatalf("expected HTTP 400 invalid_request, got %d %s, error=%v", w.Code, w.Body, err)
			}
		})
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/trips/1/cancel", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "POST" {
		t.Fatalf("wrong method: got HTTP %d and Allow=%q", w.Code, w.Header().Get("Allow"))
	}
}
