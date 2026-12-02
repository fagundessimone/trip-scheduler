package httpapi_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"trip-scheduler/internal/httpapi"
	"trip-scheduler/internal/store"
	"trip-scheduler/internal/trip"
)

func TestReferenceData(t *testing.T) {
	pool, provider := openSchemaTestDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	t.Run("query fails before migrations", func(t *testing.T) {
		_, err := store.LoadReferenceData(ctx, pool)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42P01" || !strings.Contains(err.Error(), "load garages") {
			t.Fatalf("LoadReferenceData got %v, want undefined garages table", err)
		}
	})

	applied, err := provider.Up(ctx)
	checkMigrations(t, applied, err, schemaVersion, seedVersion)

	t.Run("seeded garages and terminals", func(t *testing.T) {
		reference, err := store.LoadReferenceData(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		if garages, terminals := reference.Counts(); garages != 3 || terminals != 6 {
			t.Fatalf("loaded %d garages and %d terminals, want 3 and 6", garages, terminals)
		}
		garageRows, err := pool.Query(ctx, "SELECT id, code, name FROM garages")
		if err != nil {
			t.Fatal(err)
		}
		garages, err := pgx.CollectRows(garageRows, pgx.RowToStructByPos[trip.Garage])
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range garages {
			got, ok := reference.Garage(want.Code)
			if !ok || got != want {
				t.Errorf("Garage(%q) got %+v, found=%t, want %+v", want.Code, got, ok, want)
			}
		}
		if _, ok := reference.Garage("MISSING"); ok {
			t.Error("found a nonexistent garage")
		}

		terminalRows, err := pool.Query(ctx, "SELECT code, city, timezone FROM terminals")
		if err != nil {
			t.Fatal(err)
		}
		var want trip.Terminal
		_, err = pgx.ForEachRow(terminalRows, []any{&want.Code, &want.City, &want.Timezone}, func() error {
			got, ok := reference.Terminal(want.Code)
			if !ok || got.Code != want.Code || got.City != want.City || got.Timezone != want.Timezone ||
				got.Location == nil || got.Location.String() != want.Timezone {
				t.Errorf("Terminal(%q) got %+v, found=%t, want %+v with a resolved location", want.Code, got, ok, want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := reference.Terminal("XXX"); ok {
			t.Error("found a nonexistent terminal")
		}

		origin, _ := reference.Terminal("CBA")
		destination, _ := reference.Terminal("GYN")
		departure, err := trip.ParseLocal("2026-12-01T20:00:00", origin.Location)
		if want := time.Date(2026, time.December, 2, 0, 0, 0, 0, time.UTC); err != nil || departure != want {
			t.Fatalf("departure from CBA got %v, %v, want %v", departure, err, want)
		}
		arrival, err := trip.ParseLocal("2026-12-02T11:00:00", destination.Location)
		if want := departure.Add(14 * time.Hour); err != nil || arrival != want {
			t.Fatalf("arrival in GYN got %v, %v, want %v", arrival, err, want)
		}

		router := httpapi.NewRouter(pool.Ping, slog.Default(), reference, store.New(pool), 0)
		server := httptest.NewServer(router)
		defer server.Close()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"status":"ok"}` {
			t.Fatalf("GET /health got %d %s", response.StatusCode, body)
		}
	})

	for _, zone := range []string{"America/Not_A_Timezone", "", "Local"} {
		t.Run(fmt.Sprintf("reject timezone %q", zone), func(t *testing.T) {
			if _, err := pool.Exec(ctx, "UPDATE terminals SET timezone = $1 WHERE code = 'BSB'", zone); err != nil {
				t.Fatal(err)
			}
			reference, err := store.LoadReferenceData(ctx, pool)
			if err == nil || !strings.Contains(err.Error(), "load terminals") ||
				!strings.Contains(err.Error(), "BSB") || !strings.Contains(err.Error(), fmt.Sprintf("%q", zone)) {
				t.Fatalf("LoadReferenceData got %v, want an error identifying BSB and %q", err, zone)
			}
			if garages, terminals := reference.Counts(); garages != 0 || terminals != 0 {
				t.Fatalf("returned partially loaded reference data: %d garages and %d terminals", garages, terminals)
			}
		})
	}
}
