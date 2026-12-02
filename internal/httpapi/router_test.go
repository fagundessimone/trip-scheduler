package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"trip-scheduler/internal/store"
)

func TestRouter(t *testing.T) {
	tests := []struct {
		name, method, path, body string
		pingError                error
		status                   int
		wantPing                 bool
	}{
		{"healthy", http.MethodGet, "/health", `{"status":"ok"}`, nil, http.StatusOK, true},
		{"unhealthy", http.MethodGet, "/health", `{"error":"DATABASE_UNAVAILABLE","message":"Service Unavailable"}`, errors.New("private database detail"), http.StatusServiceUnavailable, true},
		{"wrong method", http.MethodPost, "/health", `{"error":"METHOD_NOT_ALLOWED","message":"Method Not Allowed"}`, nil, http.StatusMethodNotAllowed, false},
		{"unknown path", http.MethodGet, "/missing", `{"error":"NOT_FOUND","message":"Not Found"}`, nil, http.StatusNotFound, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			router := NewRouter(func(ctx context.Context) error {
				called = true
				if _, ok := ctx.Deadline(); !ok {
					t.Error("database check needs a deadline")
				}
				return tt.pingError
			}, slog.New(slog.NewTextHandler(io.Discard, nil)), store.ReferenceData{}, nil, 0)

			request := httptest.NewRequest(tt.method, tt.path, nil)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != tt.status || strings.TrimSpace(response.Body.String()) != tt.body {
				t.Errorf("got %d %s, want %d %s", response.Code, response.Body.String(), tt.status, tt.body)
			}
			if got := response.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("unexpected Content-Type %q", got)
			}
			if called != tt.wantPing {
				t.Errorf("called database check = %t, want %t", called, tt.wantPing)
			}
			if response.Code == http.StatusMethodNotAllowed && response.Header().Get("Allow") != "GET, HEAD" {
				t.Error("missing Allow header")
			}
		})
	}
}
