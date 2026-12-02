package httpapi_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"trip-scheduler/migrations"
)

const schemaVersion = 1

func TestDatabaseSchema(t *testing.T) {
	pool, provider := openSchemaTestDatabase(t)

	if ok := t.Run("migration lifecycle", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()

		applied, err := provider.UpTo(ctx, schemaVersion)
		checkMigrations(t, applied, err, schemaVersion)
		checkSchemaObjects(t, ctx, pool)

		rolledBack, err := provider.DownTo(ctx, 0)
		checkMigrations(t, rolledBack, err, schemaVersion)
		checkNames(t, ctx, pool, schemaTables)
		checkNames(t, ctx, pool, schemaConstraints)
		checkNames(t, ctx, pool, schemaIndexes)
		checkExtension(t, ctx, pool)

		applied, err = provider.UpTo(ctx, schemaVersion)
		checkMigrations(t, applied, err, schemaVersion)
		checkSchemaObjects(t, ctx, pool)

		repeated, err := provider.UpTo(ctx, schemaVersion)
		if err != nil || len(repeated) != 0 {
			t.Fatalf("repeat up: got %v, error %v", repeated, err)
		}
	}); !ok {
		return
	}

	fixture := insertSchemaFixtures(t, pool)
	t.Run("reference data", func(t *testing.T) { testReferenceConstraints(t, pool, fixture) })
	t.Run("trip integrity", func(t *testing.T) { testTripConstraints(t, pool, fixture) })
	t.Run("exclusion constraints", func(t *testing.T) { testTripExclusions(t, pool, fixture) })
	t.Run("concurrent driver allocation", func(t *testing.T) { testConcurrentAllocation(t, pool, fixture) })
}

func openSchemaTestDatabase(t *testing.T) (*pgxpool.Pool, *goose.Provider) {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set; schema integration tests skipped")
	}
	if databaseURL == os.Getenv("DATABASE_URL") {
		t.Fatal("TEST_DATABASE_URL must refer to a separate PostgreSQL database")
	}

	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal("invalid TEST_DATABASE_URL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	admin, err := pgxpool.NewWithConfig(ctx, cfg.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)

	schema := "trip_test_" + strings.ToLower(rand.Text())
	qualified := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+qualified); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var ownsExtension bool
		err := admin.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
				WHERE e.extname = 'btree_gist' AND n.nspname = $1
			)`, schema).Scan(&ownsExtension)
		if err != nil {
			t.Error(err)
		} else if ownsExtension {
			if _, err := admin.Exec(ctx, "DROP EXTENSION btree_gist"); err != nil {
				t.Error(err)
			}
		}
		versionTable := pgx.Identifier{schema, "goose_db_version"}.Sanitize()
		if _, err := admin.Exec(ctx, "DROP TABLE IF EXISTS "+versionTable); err != nil {
			t.Error(err)
		}
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+qualified); err != nil {
			t.Error(err)
		}
	})

	// Exclude public from the search path so the unqualified Down statements
	// can only touch tables in the schema owned by this test.
	cfg.ConnConfig.RuntimeParams["search_path"] = qualified
	cfg.MinConns = 0
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	var isolated bool
	if err := pool.QueryRow(ctx, "SELECT current_schemas(false) = ARRAY[$1::name]", schema).Scan(&isolated); err != nil {
		t.Fatal(err)
	}
	if !isolated {
		t.Fatal("rollback requires a search_path containing only the test schema")
	}

	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = db.Close() })
	provider, err := migrations.NewProvider(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := provider.DownTo(ctx, 0); err != nil {
			t.Error(err)
		}
	})
	return pool, provider
}

func checkMigrations(t *testing.T, results []*goose.MigrationResult, err error, versions ...int64) {
	t.Helper()
	if err != nil || len(results) != len(versions) {
		t.Fatalf("expected migrations %v, got %v, error %v", versions, results, err)
	}
	for i, version := range versions {
		if results[i].Source.Version != version {
			t.Fatalf("migration %d: got version %d, want %d", i, results[i].Source.Version, version)
		}
	}
}

const (
	schemaTables = `SELECT tablename FROM pg_tables
		WHERE schemaname = current_schema() AND tablename <> 'goose_db_version'`
	schemaConstraints = `SELECT c.conname FROM pg_constraint c
		JOIN pg_class r ON r.oid = c.conrelid JOIN pg_namespace n ON n.oid = r.relnamespace
		WHERE n.nspname = current_schema() AND r.relname <> 'goose_db_version'
		AND c.contype IN ('p', 'u', 'f', 'c', 'x')`
	schemaIndexes = `SELECT indexname FROM pg_indexes
		WHERE schemaname = current_schema() AND tablename <> 'goose_db_version'`
)

func checkSchemaObjects(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	checkNames(t, ctx, pool, schemaTables, "garages", "terminals", "drivers", "vehicles", "trips")
	checkNames(t, ctx, pool, schemaConstraints,
		"garages_pkey", "garages_code_key", "garages_code_format",
		"terminals_pkey", "terminals_code_format",
		"drivers_pkey", "drivers_registration_key", "drivers_registration_range", "drivers_garage_fkey",
		"vehicles_pkey", "vehicles_prefix_key", "vehicles_prefix_format", "vehicles_garage_fkey",
		"trips_pkey", "trips_external_id_key", "trips_external_id_format", "trips_garage_fkey",
		"trips_line_code_format", "trips_origin_fkey", "trips_destination_fkey", "trips_status_valid",
		"trips_driver_fkey", "trips_vehicle_fkey", "trips_arrival_after_departure", "trips_rest_after_arrival",
		"trips_allocation_is_pair", "trips_cancelled_has_no_allocation", "trips_driver_busy", "trips_vehicle_busy")
	checkNames(t, ctx, pool, schemaIndexes,
		"garages_pkey", "garages_code_key", "terminals_pkey", "drivers_pkey", "drivers_registration_key",
		"vehicles_pkey", "vehicles_prefix_key", "trips_pkey", "trips_external_id_key",
		"trips_driver_busy", "trips_vehicle_busy", "trips_garage_departure")
	checkExtension(t, ctx, pool)
}

func checkNames(t *testing.T, ctx context.Context, pool *pgxpool.Pool, query string, want ...string) {
	t.Helper()
	rows, err := pool.Query(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("catalog query %q returned %v, want %v", query, got, want)
	}
}

func checkExtension(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	var extension string
	if err := pool.QueryRow(ctx, "SELECT extname FROM pg_extension WHERE extname = 'btree_gist'").Scan(&extension); err != nil {
		t.Fatalf("check btree_gist: %v", err)
	}
}

func checkConstraint(t *testing.T, err error, state, name string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != state || pgErr.ConstraintName != name {
		t.Fatalf("expected PostgreSQL %s (%s), got %v", state, name, err)
	}
}
