package store

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/pgtest"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func migrationFS(files ...string) fstest.MapFS {
	fsys := fstest.MapFS{}
	names := []string{"0001_a.sql", "0002_b.sql", "0003_c.sql"}
	for i, sql := range files {
		fsys["migrations/"+names[i]] = &fstest.MapFile{Data: []byte(sql)}
	}
	return fsys
}

func exists(t *testing.T, pool *pgxpool.Pool, relation string) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(), "SELECT to_regclass($1) IS NOT NULL", relation).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func recorded(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM schema_migration").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMigrationsCommitOneFileAtATime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	good := "CREATE TABLE a (id int);"
	bad := "CREATE TABLE b (id int); SELECT 1 / 0;"
	if err := migrate(ctx, pool, migrationFS(good, bad)); err == nil {
		t.Fatal("failing migration reported success")
	}
	if !exists(t, pool, "a") || recorded(t, pool) != 1 {
		t.Errorf("migration before the failing one: table a exists %v, %d recorded; want true, 1",
			exists(t, pool, "a"), recorded(t, pool))
	}
	if exists(t, pool, "b") {
		t.Error("failing migration left table b behind")
	}

	fixed := "CREATE TABLE b (id int);"
	if err := migrate(ctx, pool, migrationFS(good, fixed)); err != nil {
		t.Fatalf("rerun with the failing migration fixed: %v", err)
	}
	if !exists(t, pool, "b") || recorded(t, pool) != 2 {
		t.Errorf("after the fix: table b exists %v, %d recorded; want true, 2", exists(t, pool, "b"), recorded(t, pool))
	}
}

func TestNoTransactionMarkerRunsOutsideATransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	table := "CREATE TABLE a (id int);"
	index := "CREATE INDEX CONCURRENTLY a_id ON a (id);\n"

	pool := pgtest.NewPool(t)
	if err := migrate(ctx, pool, migrationFS(table, index)); err == nil {
		t.Fatal("CREATE INDEX CONCURRENTLY without the marker ran, so migrations are not in a transaction")
	}

	pool = pgtest.NewPool(t)
	if err := migrate(ctx, pool, migrationFS(table, noTransactionMarker+"\n"+index)); err != nil {
		t.Fatalf("CREATE INDEX CONCURRENTLY with the marker: %v", err)
	}
	if !exists(t, pool, "a_id") || recorded(t, pool) != 2 {
		t.Errorf("index exists %v, %d recorded; want true, 2", exists(t, pool, "a_id"), recorded(t, pool))
	}
}

func TestMigrateRefusesAChangedMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	if err := migrate(ctx, pool, migrationFS("CREATE TABLE a (id int);")); err != nil {
		t.Fatal(err)
	}
	edited := migrationFS("CREATE TABLE a (id bigint);", "CREATE TABLE b (id int);")
	if err := migrate(ctx, pool, edited); !errors.Is(err, ErrMigrationChanged) {
		t.Fatalf("edited applied migration: error = %v, want ErrMigrationChanged", err)
	}
	if exists(t, pool, "b") {
		t.Error("Migrate applied a pending migration after finding an edited one")
	}
}

func TestMigrationGivesUpOnABusyTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	table := "CREATE TABLE a (id int);"
	if err := migrate(ctx, pool, migrationFS(table)); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "LOCK TABLE a IN ACCESS SHARE MODE"); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	err = migrate(ctx, pool, migrationFS(table, "ALTER TABLE a ADD COLUMN b int;"))
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("ALTER TABLE on a locked table: error = %v, want lock_not_available (55P03)", err)
	}
	if elapsed := time.Since(start); elapsed > 30*time.Second {
		t.Errorf("Migrate waited %v for the lock", elapsed)
	}
}
