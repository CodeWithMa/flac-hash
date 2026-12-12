package store_test

import (
	"context"
	"sync"
	"testing"

	"github.com/CodeWithMa/flac-hash/internal/pgtest"
	"github.com/CodeWithMa/flac-hash/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

func appliedMigrations(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM schema_migration").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMigrateEmptyDatabaseThenAgain(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"submitter", "audio", "submission", "observation"} {
		var exists bool
		if err := pool.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Errorf("table %s missing after Migrate", table)
		}
	}
	applied := appliedMigrations(t, pool)
	if applied == 0 {
		t.Fatal("no migrations recorded")
	}
	if _, err := pool.Exec(ctx, "INSERT INTO submitter (name, key_hash) VALUES ('kept', $1)", make([]byte, 32)); err != nil {
		t.Fatal(err)
	}

	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if got := appliedMigrations(t, pool); got != applied {
		t.Errorf("second Migrate recorded %d migrations, want %d", got, applied)
	}
	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM submitter").Scan(&n); err != nil || n != 1 {
		t.Errorf("submitter rows after second Migrate = %d, %v; want 1", n, err)
	}
}

func TestMigrateConcurrently(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	const instances = 8
	errs := make([]error, instances)
	var wg sync.WaitGroup
	for i := range instances {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = store.Migrate(ctx, pool)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("instance %d: %v", i, err)
		}
	}
	first := appliedMigrations(t, pool)
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if got := appliedMigrations(t, pool); got != first || got == 0 {
		t.Errorf("migrations recorded = %d after concurrent run, %d after another; want equal and nonzero", first, got)
	}
}

func TestMigrateRefusesNewerDatabase(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO schema_migration (version, name, checksum) VALUES (9999, '9999_future.sql', '')"); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, pool); err == nil {
		t.Error("Migrate accepted a database with an unknown newer migration")
	}
}
