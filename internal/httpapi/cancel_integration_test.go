package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"trip-scheduler/internal/store"
)

func TestCancellationPostgreSQL(t *testing.T) {
	pool, provider := openSchemaTestDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	applied, err := provider.UpTo(ctx, schemaVersion)
	checkMigrations(t, applied, err, schemaVersion)
	fixture := insertSchemaFixtures(t, pool)
	reference, err := store.LoadReferenceData(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	server := newSyncServer(pool, reference, fixtureRest)
	defer server.Close()
	garage := fixture.garages[0]

	t.Run("idempotence, history and release", func(t *testing.T) {
		id := insertAllocationTrip(t, ctx, pool, garage, 1800, 0, "scheduled")
		pair := insertAllocationPair(t, ctx, pool, garage, 1800)
		requireAllocation(t, ctx, server, id, pair.registration, pair.prefix, 200, "")
		_, expected := readSyncTrip(t, ctx, pool, "FIX01800")
		expected.status, expected.driver, expected.vehicle = "cancelled", nil, nil

		for range 2 {
			requireCancellation(t, postCancel(ctx, server, id), id, 200, "")
			storedID, saved := readSyncTrip(t, ctx, pool, "FIX01800")
			if storedID != id || saved != expected {
				t.Fatalf("cancellation changed historical data: id=%d trip=%+v want %+v", storedID, saved, expected)
			}
		}
		requireAllocation(t, ctx, server, id, pair.registration, pair.prefix, 409, "trip_cancelled")
		overlap := insertAllocationTrip(t, ctx, pool, garage, 1801, 0, "scheduled")
		requireAllocation(t, ctx, server, overlap, pair.registration, pair.prefix, 200, "")
		assertAllocationPair(t, ctx, pool, overlap, &pair.driver, &pair.vehicle)
	})

	t.Run("legacy version guard and reactivation", func(t *testing.T) {
		const externalID = "FIX01810"
		id := insertAllocationTrip(t, ctx, pool, garage, 1810, 0, "scheduled")
		version := storedAllocationVersion(t, ctx, pool, id)
		requireCancellation(t, postCancel(ctx, server, id), id, 200, "")
		format := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
		stale := requireSyncBatch(t, ctx, server, syncEvent(externalID, format(version.Add(-time.Minute)), nil),
			syncEvent(externalID, format(version), nil))
		requireSyncResults(t, stale, "ignored_stale", "ignored_stale")
		assertSyncUnallocated(t, ctx, pool, id, externalID, "cancelled")
		if actual := storedAllocationVersion(t, ctx, pool, id); !actual.Equal(version) {
			t.Fatalf("stale events changed the version: %s", actual)
		}

		legacyCancel := version.Add(time.Minute)
		requireSyncResults(t, requireSyncBatch(t, ctx, server, syncEvent(externalID, format(legacyCancel),
			func(event map[string]string) { event["status"] = "cancelled" })), "applied")
		assertSyncUnallocated(t, ctx, pool, id, externalID, "cancelled")
		if actual := storedAllocationVersion(t, ctx, pool, id); !actual.Equal(legacyCancel) {
			t.Fatalf("legacy cancellation did not advance the version: %s", actual)
		}

		reactivated := version.Add(2 * time.Minute)
		requireSyncResults(t, requireSyncBatch(t, ctx, server, syncEvent(externalID, format(reactivated), nil)), "applied")
		assertSyncUnallocated(t, ctx, pool, id, externalID, "scheduled")
		requireCancellation(t, postCancel(ctx, server, id), id, 200, "")
		assertSyncUnallocated(t, ctx, pool, id, externalID, "cancelled")
		if actual := storedAllocationVersion(t, ctx, pool, id); !actual.Equal(reactivated) {
			t.Fatalf("local cancellation after reactivation changed the version: %s", actual)
		}
	})

	t.Run("concurrent allocation", func(t *testing.T) {
		const externalID = "FIX01820"
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		id := insertAllocationTrip(t, ctx, pool, garage, 1820, 0, "scheduled")
		pair := insertAllocationPair(t, ctx, pool, garage, 1820)
		start := make(chan struct{})
		cancelled := concurrentCancel(ctx, server, id, start)
		allocated := make(chan allocationOutcome, 1)
		go func() {
			<-start
			status, body, err := postAllocation(ctx, server, id, pair.registration, pair.prefix)
			allocated <- allocationOutcome{status: status, body: body, err: err}
		}()
		close(start)
		requireCancellation(t, awaitCancellation(t, ctx, cancelled), id, 200, "")
		select {
		case result := <-allocated:
			if result.err != nil || !(result.status == 200 || result.status == 409 && result.body.Error == "trip_cancelled") {
				t.Fatalf("unexpected allocation result: %+v", result)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		assertSyncUnallocated(t, ctx, pool, id, externalID, "cancelled")
	})

	t.Run("concurrent legacy schedule", func(t *testing.T) {
		const externalID = "FIX01830"
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		id := insertAllocationTrip(t, ctx, pool, garage, 1830, 0, "scheduled")
		pair := insertAllocationPair(t, ctx, pool, garage, 1830)
		requireAllocation(t, ctx, server, id, pair.registration, pair.prefix, 200, "")
		version := storedAllocationVersion(t, ctx, pool, id).Add(time.Hour)
		start := make(chan struct{})
		cancelled := concurrentCancel(ctx, server, id, start)
		synced := make(chan syncHTTPCall, 1)
		go func() {
			<-start
			status, body, err := postSync(ctx, server, syncEvent(externalID, version.UTC().Format(time.RFC3339), nil))
			synced <- syncHTTPCall{status: status, body: body, err: err}
		}()
		close(start)
		requireCancellation(t, awaitCancellation(t, ctx, cancelled), id, 200, "")
		select {
		case result := <-synced:
			requireSyncResults(t, decodeSyncCall(t, result), "applied")
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		storedID, saved := readSyncTrip(t, ctx, pool, externalID)
		if storedID != id || !saved.sourceUpdatedAt.Equal(version) || saved.driver != nil || saved.vehicle != nil ||
			(saved.status != "scheduled" && saved.status != "cancelled") {
			t.Fatalf("invalid final state after cancellation and sync: %+v", saved)
		}
	})

	t.Run("not found, persistence failure and database unavailable", func(t *testing.T) {
		missing := int64(999999)
		requireCancellation(t, postCancel(ctx, server, missing), missing, 404, "trip_not_found")
		id := insertAllocationTrip(t, ctx, pool, garage, 1840, 0, "scheduled")
		pair := insertAllocationPair(t, ctx, pool, garage, 1840)
		requireAllocation(t, ctx, server, id, pair.registration, pair.prefix, 200, "")
		if _, err := pool.Exec(ctx, `ALTER TABLE trips ADD CONSTRAINT test_cancel_failure
			CHECK (external_id <> 'FIX01840' OR status <> 'cancelled')`); err != nil {
			t.Fatal(err)
		}
		failed := postCancel(ctx, server, id)
		requireCancellation(t, failed, id, 500, "internal_error")
		if failed.body.Message != http.StatusText(http.StatusInternalServerError) {
			t.Fatalf("unexpected persistence message: %q", failed.body.Message)
		}
		_, saved := readSyncTrip(t, ctx, pool, "FIX01840")
		if saved.status != "scheduled" {
			t.Fatalf("failed cancellation changed the status: %s", saved.status)
		}
		assertAllocationPair(t, ctx, pool, id, &pair.driver, &pair.vehicle)

		closed, err := pgxpool.NewWithConfig(ctx, pool.Config())
		if err != nil {
			t.Fatal(err)
		}
		closed.Close()
		unavailable := newSyncServer(closed, reference, fixtureRest)
		defer unavailable.Close()
		requireCancellation(t, postCancel(ctx, unavailable, id), id, 503, "database_unavailable")
	})
}

type cancellationCall struct {
	status int
	body   struct {
		TripID  int64 `json:"trip_id"`
		Status  string
		Error   string
		Message string
	}
	err error
}

func postCancel(ctx context.Context, server *httptest.Server, id int64) cancellationCall {
	var result cancellationCall
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/trips/%d/cancel", server.URL, id), nil)
	if err != nil {
		result.err = err
		return result
	}
	response, err := server.Client().Do(request)
	if err != nil {
		result.err = err
		return result
	}
	defer response.Body.Close()
	result.status = response.StatusCode
	result.err = json.NewDecoder(response.Body).Decode(&result.body)
	return result
}

func requireCancellation(t *testing.T, result cancellationCall, id int64, status int, code string) {
	t.Helper()
	if result.err != nil || result.status != status || result.body.Error != code ||
		(status == http.StatusOK && (result.body.TripID != id || result.body.Status != "cancelled")) {
		t.Fatalf("cancellation got HTTP %d %+v, error=%v, want HTTP %d %s", result.status, result.body, result.err, status, code)
	}
}

func concurrentCancel(ctx context.Context, server *httptest.Server, id int64, start <-chan struct{}) <-chan cancellationCall {
	result := make(chan cancellationCall, 1)
	go func() {
		<-start
		result <- postCancel(ctx, server, id)
	}()
	return result
}

func awaitCancellation(t *testing.T, ctx context.Context, result <-chan cancellationCall) cancellationCall {
	t.Helper()
	select {
	case call := <-result:
		return call
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return cancellationCall{}
	}
}
