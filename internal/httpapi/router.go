package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"trip-scheduler/internal/store"
)

type router struct {
	*http.ServeMux
	referenceData store.ReferenceData
	trips         *store.Store
	minimumRest   time.Duration
}

func NewRouter(ping func(context.Context) error, logger *slog.Logger, referenceData store.ReferenceData, trips *store.Store, minimumRest time.Duration) http.Handler {
	mux := http.NewServeMux()
	router := &router{ServeMux: mux, referenceData: referenceData, trips: trips, minimumRest: minimumRest}
	mux.HandleFunc("GET /health", health(ping, logger))
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")
	})
	mux.HandleFunc("POST /sync/trips", router.syncTrips(ping, logger))
	mux.HandleFunc("/sync/trips", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")
	})
	mux.HandleFunc("POST /trips/{id}/allocate", router.allocate(ping, logger))
	mux.HandleFunc("/trips/{id}/allocate", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")
	})
	mux.HandleFunc("POST /trips/{id}/cancel", router.cancelTrip(ping, logger))
	mux.HandleFunc("/trips/{id}/cancel", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")
	})
	mux.HandleFunc("GET /garages/{code}/daily-schedule", router.dailySchedule(ping, logger))
	mux.HandleFunc("/garages/{code}/daily-schedule", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")
	})
	mux.HandleFunc("GET /garages/{code}/export", router.exportSchedule(ping, logger))
	mux.HandleFunc("/garages/{code}/export", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "NOT_FOUND")
	})
	return router
}

func parseTripID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 63)
	if err != nil || id == 0 {
		writeErrorMessage(w, http.StatusBadRequest, "invalid_request", "id deve ser um inteiro positivo")
		return 0, false
	}
	return int64(id), true
}

func validReferenceCode(code string) bool {
	if len(code) == 0 || len(code) > 6 {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}
