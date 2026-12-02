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

	"trip-scheduler/internal/store"
)

func TestAllocateRejectsInvalidRequest(t *testing.T) {
	const valid = `{"driver_registration":"12345","vehicle_prefix":"40512"}`
	router := NewRouter(func(context.Context) error { return nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)), store.ReferenceData{}, nil, 0)
	for _, tt := range []struct{ name, id, body string }{
		{"id is not numeric", "abc", valid},
		{"id is zero", "0", valid},
		{"id is negative", "-1", valid},
		{"id overflows int64", "9223372036854775808", valid},
		{"malformed JSON", "1", `{"driver_registration":`},
		{"trailing JSON", "1", valid + ` {}`},
		{"array", "1", `[]`},
		{"missing driver", "1", `{"vehicle_prefix":"40512"}`},
		{"driver must be a string", "1", `{"driver_registration":12345,"vehicle_prefix":"40512"}`},
		{"driver is zero", "1", `{"driver_registration":"0","vehicle_prefix":"40512"}`},
		{"driver above maximum", "1", `{"driver_registration":"100000000","vehicle_prefix":"40512"}`},
		{"driver has nine digits including zeros", "1", `{"driver_registration":"000012345","vehicle_prefix":"40512"}`},
		{"driver with sign", "1", `{"driver_registration":"+12345","vehicle_prefix":"40512"}`},
		{"driver with spaces", "1", `{"driver_registration":"12345 ","vehicle_prefix":"40512"}`},
		{"missing vehicle", "1", `{"driver_registration":"12345"}`},
		{"vehicle too long", "1", `{"driver_registration":"12345","vehicle_prefix":"ABCDEFG"}`},
		{"vehicle lowercase", "1", `{"driver_registration":"12345","vehicle_prefix":"abc"}`},
		{"vehicle non-ASCII", "1", `{"driver_registration":"12345","vehicle_prefix":"É1"}`},
		{"vehicle with space", "1", `{"driver_registration":"12345","vehicle_prefix":"AB 1"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/trips/"+tt.id+"/allocate", strings.NewReader(tt.body)))
			var body struct{ Error, Message string }
			err := json.Unmarshal(w.Body.Bytes(), &body)
			if err != nil || w.Code != http.StatusBadRequest || body.Error != "invalid_request" || body.Message == "" {
				t.Fatalf("expected HTTP 400 invalid_request, got %d %s, error=%v", w.Code, w.Body, err)
			}
		})
	}
	for _, streamed := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodPost, "/trips/1/allocate",
			strings.NewReader(valid+strings.Repeat(" ", maxAllocationBody)))
		if streamed {
			req.ContentLength = -1
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), `"body_too_large"`) {
			t.Fatalf("oversized body (streamed=%t): got HTTP %d %s", streamed, w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/trips/1/allocate", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "POST" {
		t.Fatalf("wrong method: got HTTP %d and Allow=%q", w.Code, w.Header().Get("Allow"))
	}
}
