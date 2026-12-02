package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"trip-scheduler/internal/store"
	"trip-scheduler/internal/trip"
)

func TestSyncBatchEnvelope(t *testing.T) {
	for _, tt := range []struct {
		name, body, code string
		status           int
		streamed         bool
	}{
		{"malformed", `{"trips":[}`, "INVALID_SYNC_REQUEST", 400, false},
		{"array", `[]`, "INVALID_SYNC_REQUEST", 400, false},
		{"null envelope", `null`, "INVALID_SYNC_REQUEST", 400, false},
		{"missing trips", `{}`, "INVALID_SYNC_REQUEST", 400, false},
		{"null trips", `{"trips":null}`, "INVALID_SYNC_REQUEST", 400, false},
		{"wrong trips type", `{"trips":{}}`, "INVALID_SYNC_REQUEST", 400, false},
		{"trailing JSON", `{"trips":[]} {}`, "INVALID_SYNC_REQUEST", 400, false},
		{"empty batch", `{"trips":[]}`, "", 200, false},
		{"body too large", strings.Repeat(" ", maxSyncBody+1), "BODY_TOO_LARGE", 413, false},
		{"stream too large", strings.Repeat(" ", maxSyncBody+1), "BODY_TOO_LARGE", 413, true},
		{"too many items", `{"trips":[` + strings.Repeat("null,", maxSyncTrips) + "null]}", "TOO_MANY_TRIPS", 400, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			router := syncValidationRouter(t)
			req := httptest.NewRequest(http.MethodPost, "/sync/trips", strings.NewReader(tt.body))
			if tt.streamed {
				req.ContentLength = -1
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.code) {
				t.Fatalf("got HTTP %d %s, want %d with %s", w.Code, w.Body, tt.status, tt.code)
			}
			if tt.status == http.StatusOK && !strings.Contains(w.Body.String(), `"results":[]`) {
				t.Fatalf("empty batch: got %s, want empty results array", w.Body)
			}
		})
	}
}

func TestSyncRejectsInvalidItems(t *testing.T) {
	router := syncValidationRouter(t)
	for _, tt := range []struct {
		name, field, value, errorContains string
	}{
		{"missing required field", "external_id", "", "external_id"},
		{"external ID has space", "external_id", "BAD ID", "external_id"},
		{"external ID too long", "external_id", "1234567890123", "external_id"},
		{"line code non ASCII", "line_code", "LÁ", "line_code"},
		{"line code too long", "line_code", "1234567", "line_code"},
		{"unknown garage", "garage_code", "GAR99", "garagem"},
		{"unknown origin", "origin", "XXX", "terminal de origem desconhecido: XXX"},
		{"unknown destination", "destination", "XXX", "terminal de destino desconhecido: XXX"},
		{"invalid departure", "departure", "2026-02-30T12:00:00", "departure"},
		{"offset on arrival", "arrival", "2026-12-02T11:00:00-03:00", "arrival"},
		{"earlier arrival", "arrival", "2026-12-01T20:59:59", "posterior"},
		{"equal arrival", "arrival", "2026-12-01T21:00:00", "posterior"},
		{"invalid status", "status", "Scheduled", "status"},
		{"invalid updated_at", "updated_at", "2026-11-31T14:05:00Z", "updated_at"},
		{"missing updated_at zone", "updated_at", "2026-11-30T14:05:00", "updated_at"},
		{"invalid updated_at offset", "updated_at", "2026-11-30T14:05:00+24:00", "updated_at"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var fields map[string]string
			if err := json.Unmarshal([]byte(validSyncTripJSON), &fields); err != nil {
				t.Fatal(err)
			}
			if tt.value == "" {
				delete(fields, tt.field)
			} else {
				fields[tt.field] = tt.value
			}
			item, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			checkInvalidSyncResponse(t, router, string(item), tt.errorContains)
		})
	}
	checkInvalidSyncResponse(t, router, "42", "estrutura da viagem inválida")
	checkInvalidSyncResponse(t, router, `{"external_id":42}`, "estrutura da viagem inválida")
}

const validSyncTripJSON = `{"external_id":"V20261201001","garage_code":"GAR01","line_code":"L1020",
	"origin":"CBA","destination":"GYN","departure":"2026-12-01T20:00:00","arrival":"2026-12-02T11:00:00",
	"status":"scheduled","updated_at":"2026-11-30T14:05:00Z"}`

func checkInvalidSyncResponse(t *testing.T, router http.Handler, item, wantError string) {
	t.Helper()
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sync/trips", strings.NewReader(`{"trips":[`+item+` ]}`)))
	var response syncResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || response.Received != 1 || response.Failed != 1 ||
		response.Applied != 0 || response.Ignored != 0 || len(response.Results) != 1 ||
		response.Results[0].Index != 0 || response.Results[0].Result != "failed" ||
		!strings.Contains(response.Results[0].Error, wantError) {
		t.Fatalf("got HTTP %d %s, want indexed failed item with %q", w.Code, w.Body, wantError)
	}
}

func syncValidationRouter(t *testing.T) http.Handler {
	t.Helper()
	cuiaba, err := time.LoadLocation("America/Cuiaba")
	if err != nil {
		t.Fatal(err)
	}
	goiania, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	reference := store.NewReferenceData([]trip.Garage{{ID: 1, Code: "GAR01"}},
		[]trip.Terminal{{Code: "CBA", Location: cuiaba}, {Code: "GYN", Location: goiania}})
	return NewRouter(func(context.Context) error { return nil }, slog.New(slog.NewTextHandler(io.Discard, nil)), reference, nil, 8*time.Hour)
}
