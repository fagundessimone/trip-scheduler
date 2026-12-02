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

func TestDailyScheduleValidation(t *testing.T) {
	reference := store.NewReferenceData([]trip.Garage{{ID: 1, Code: "GAR01"}}, nil)
	router := NewRouter(func(context.Context) error { return nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)), reference, nil, 0)
	for _, tt := range []struct {
		name, code, query, errorCode string
		status                       int
	}{
		{"missing date", "GAR01", "", "invalid_request", 400},
		{"empty date", "GAR01", "?date=", "invalid_request", 400},
		{"invalid format", "GAR01", "?date=2026-12-1", "invalid_request", 400},
		{"nonexistent date", "GAR01", "?date=2026-02-29", "invalid_request", 400},
		{"year zero", "GAR01", "?date=0000-01-01", "invalid_request", 400},
		{"timestamp", "GAR01", "?date=2026-12-01T00:00:00Z", "invalid_request", 400},
		{"lowercase garage", "gar01", "?date=2026-12-01", "invalid_request", 400},
		{"garage too long", "GAR1234", "?date=2026-12-01", "invalid_request", 400},
		{"garage contains punctuation", "GAR-1", "?date=2026-12-01", "invalid_request", 400},
		{"unknown garage", "XYZ", "?date=2026-12-01", "garage_not_found", 404},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/garages/"+tt.code+"/daily-schedule"+tt.query, nil))
			var response struct{ Error string }
			err := json.Unmarshal(w.Body.Bytes(), &response)
			if err != nil || w.Code != tt.status || response.Error != tt.errorCode {
				t.Fatalf("got HTTP %d %s, error=%v, want %d %s", w.Code, w.Body, err, tt.status, tt.errorCode)
			}
		})
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/garages/GAR01/daily-schedule", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("wrong method: got HTTP %d with Allow=%q", w.Code, w.Header().Get("Allow"))
	}
}

func TestFormatDailySchedule(t *testing.T) {
	origin, err := time.LoadLocation("America/Cuiaba")
	if err != nil {
		t.Fatal(err)
	}
	destination, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	reference := store.NewReferenceData(nil, []trip.Terminal{
		{Code: "CBA", Timezone: origin.String(), Location: origin},
		{Code: "GYN", Timezone: destination.String(), Location: destination},
	})
	departure := time.Date(2026, time.December, 2, 0, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name, status string
		allocation   *trip.Allocation
		situation    string
	}{
		{"allocated", trip.StatusScheduled, &trip.Allocation{DriverRegistration: 12345, DriverName: "Alex", VehiclePrefix: "40512"}, "A"},
		{"pending", trip.StatusScheduled, nil, "P"},
		{"cancelled", trip.StatusCancelled, nil, "C"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			entry := trip.ScheduleEntry{
				ID: 1, ExternalID: "V20261201001", LineCode: "L1020", OriginCode: "CBA", DestinationCode: "GYN",
				OriginTimezone: origin.String(), DestinationTimezone: destination.String(),
				DepartureAt: departure, ArrivalAt: departure.Add(14 * time.Hour), Status: tt.status, Allocation: tt.allocation,
			}
			response, err := formatDailySchedule(reference, "GAR01", "2026-12-01", []trip.ScheduleEntry{entry})
			if err != nil || len(response.Trips) != 1 {
				t.Fatalf("got %+v, error=%v", response, err)
			}
			got := response.Trips[0]
			if got.Departure != "2026-12-01T20:00:00" || got.Arrival != "2026-12-02T11:00:00" ||
				got.Situation != tt.situation || got.Status != tt.status {
				t.Fatalf("unexpected trip display: %+v", got)
			}
			if tt.allocation == nil {
				raw, err := json.Marshal(got)
				if err != nil || !strings.Contains(string(raw), `"allocation":null`) {
					t.Fatalf("missing null allocation: %s %v", raw, err)
				}
			} else if got.Allocation == nil || got.Allocation.DriverRegistration != 12345 ||
				got.Allocation.DriverName != "Alex" || got.Allocation.VehiclePrefix != "40512" {
				t.Fatalf("unexpected allocation: %+v", got.Allocation)
			}
		})
	}

	cancelled := trip.ScheduleEntry{Status: trip.StatusCancelled, Allocation: &trip.Allocation{}}
	if cancelled.Situation() != "C" {
		t.Fatalf("cancelled status must take precedence, got %q", cancelled.Situation())
	}
	empty, err := formatDailySchedule(reference, "GAR01", "2026-12-25", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(empty)
	if err != nil || string(raw) != `{"garage_code":"GAR01","date":"2026-12-25","trips":[]}` {
		t.Fatalf("unexpected empty schedule: %s %v", raw, err)
	}
	if _, err := formatDailySchedule(reference, "GAR01", "2026-12-01", []trip.ScheduleEntry{
		{OriginCode: "CBA", DestinationCode: "XXX"},
	}); err == nil {
		t.Fatal("missing destination reference was accepted")
	}
	if _, err := formatDailySchedule(reference, "GAR01", "2026-12-01", []trip.ScheduleEntry{{
		OriginCode: "CBA", DestinationCode: "GYN", OriginTimezone: origin.String(), DestinationTimezone: "UTC",
	}}); err == nil {
		t.Fatal("timezone inconsistent with the loaded data was accepted")
	}
}
