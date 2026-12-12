package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

const (
	// migrateLockKey is the pg_advisory_lock key that serialises Migrate
	// across processes sharing one database.
	migrateLockKey = 0x666c61632d68 // "flac-h"

	// migrateLockTimeout bounds how long a migration waits for a table lock,
	// so DDL queued behind a long query fails instead of stalling every
	// query queued behind the DDL.
	migrateLockTimeout = "5s"

	// noTransactionMarker as a file's first line runs that file outside a
	// transaction, as CREATE INDEX CONCURRENTLY needs. Such a file must hold
	// one statement and be safe to rerun, because a crash between running it
	// and recording it runs it again.
	noTransactionMarker = "-- migrate:no-transaction"
)

// ErrMigrationChanged means a migration file differs from the one applied to
// the database. Applied migrations must never be edited.
var ErrMigrationChanged = errors.New("applied migration has changed")

type migration struct {
	version       int
	name          string
	sql           string
	checksum      [32]byte
	noTransaction bool
}

// Migrate brings the schema up to date. It holds an advisory lock while it
// works, so concurrent callers wait for the first and then find nothing to
// do. Each migration runs in its own transaction unless it is marked to run
// outside one. Migrate refuses a database that holds a migration this binary
// does not know, or one whose recorded checksum differs from the file's.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return migrate(ctx, pool, migrationFiles)
}

func migrate(ctx context.Context, pool *pgxpool.Pool, files fs.FS) error {
	migrations, err := loadMigrations(files)
	if err != nil {
		return err
	}
	pooled, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// Closing the connection releases the advisory lock and drops the
	// session settings, so none of them leak back into the pool.
	conn := pooled.Hijack()
	defer func() { _ = conn.Close(context.Background()) }()

	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrateLockKey); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "SET lock_timeout = '"+migrateLockTimeout+"'"); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migration (
		version integer PRIMARY KEY,
		name text NOT NULL,
		checksum bytea NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return err
	}

	isDone := make(map[int]bool)
	var (
		version  int
		checksum []byte
	)
	rows, _ := conn.Query(ctx, "SELECT version, checksum FROM schema_migration ORDER BY version")
	_, err = pgx.ForEachRow(rows, []any{&version, &checksum}, func() error {
		if version > len(migrations) {
			return fmt.Errorf("database has migration %d, newer than this binary knows", version)
		}
		if m := migrations[version-1]; !bytes.Equal(checksum, m.checksum[:]) {
			return fmt.Errorf("%w: %s", ErrMigrationChanged, m.name)
		}
		isDone[version] = true
		return nil
	})
	if err != nil {
		return err
	}

	for _, m := range migrations {
		if isDone[m.version] {
			continue
		}
		if err := apply(ctx, conn, m); err != nil {
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
	}
	return nil
}

func apply(ctx context.Context, conn *pgx.Conn, m migration) error {
	const record = "INSERT INTO schema_migration (version, name, checksum) VALUES ($1, $2, $3)"
	if m.noTransaction {
		if _, err := conn.Exec(ctx, m.sql); err != nil {
			return err
		}
		_, err := conn.Exec(ctx, record, m.version, m.name, m.checksum[:])
		return err
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, m.sql); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, record, m.version, m.name, m.checksum[:])
		return err
	})
}

// loadMigrations reads migrations/NNNN_name.sql in version order. Versions
// must start at 1 and have no gaps.
func loadMigrations(files fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(files, "migrations")
	if err != nil {
		return nil, err
	}
	var migrations []migration
	for i, e := range entries {
		prefix, _, ok := strings.Cut(e.Name(), "_")
		version, err := strconv.Atoi(prefix)
		if !ok || err != nil || version != i+1 {
			return nil, fmt.Errorf("migration file %s: want version %d", e.Name(), i+1)
		}
		sql, err := fs.ReadFile(files, "migrations/"+e.Name())
		if err != nil {
			return nil, err
		}
		firstLine, _, _ := strings.Cut(string(sql), "\n")
		migrations = append(migrations, migration{
			version:       version,
			name:          e.Name(),
			sql:           string(sql),
			checksum:      sha256.Sum256(sql),
			noTransaction: strings.TrimSpace(firstLine) == noTransactionMarker,
		})
	}
	return migrations, nil
}
