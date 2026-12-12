// Package pgtest gives each test its own empty Postgres database on the
// server named by FLAC_HASH_TEST_DATABASE_URL. `make test` starts that server.
package pgtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const envURL = "FLAC_HASH_TEST_DATABASE_URL"

// NewPool creates an empty database for this test, returns a pool connected
// to it, and drops the database when the test ends. It fails the test when no
// server is configured, so a missing database never passes as a skip.
func NewPool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), NewDatabase(t))
	if err != nil {
		t.Fatalf("pgtest: pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// NewDatabase creates an empty database for this test and returns its
// connection URL. The database is dropped, with any connections still open
// to it, when the test ends.
func NewDatabase(t testing.TB) string {
	t.Helper()
	ctx := context.Background()
	admin := adminConfig(t)

	var b [8]byte
	_, _ = rand.Read(b[:])
	name := "test_" + hex.EncodeToString(b[:])

	conn, err := pgx.ConnectConfig(ctx, admin.Copy())
	if err != nil {
		t.Fatalf("pgtest: connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("pgtest: create database: %v", err)
	}
	t.Cleanup(func() {
		conn, err := pgx.ConnectConfig(ctx, admin.Copy())
		if err != nil {
			t.Errorf("pgtest: connect for cleanup: %v", err)
			return
		}
		defer func() { _ = conn.Close(ctx) }()
		if _, err := conn.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("pgtest: drop database: %v", err)
		}
	})

	u, err := url.Parse(os.Getenv(envURL))
	if err != nil {
		t.Fatalf("pgtest: %s: %v", envURL, err)
	}
	u.Path = "/" + name
	return u.String()
}

func adminConfig(t testing.TB) *pgx.ConnConfig {
	t.Helper()
	url := os.Getenv(envURL)
	if url == "" {
		t.Fatalf("pgtest: %s is not set; run the tests with `make test`", envURL)
	}
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatalf("pgtest: %s: %v", envURL, err)
	}
	return cfg
}
