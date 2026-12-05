// Package migrations applies the embedded goose migrations at startup.
//
// Migrations are forward-only: files carry no Down section. Postgres runs under
// a session advisory lock so concurrent replicas migrate one at a time; SQLite
// migrates under BEGIN IMMEDIATE on a sidecar lock database (see lockSQLite).
package migrations

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// lockTimeout bounds how long a SQLite start waits for another migrator.
const lockTimeout = 60 * time.Second

// busyTimeoutPragma sets the SQLite wait for a competing writer to lockTimeout.
var busyTimeoutPragma = fmt.Sprintf("PRAGMA busy_timeout = %d", lockTimeout.Milliseconds())

// openSQLiteFile opens path as its own handle whose every pooled connection
// has busy_timeout set, so a writer outside the migrator never surfaces
// SQLITE_BUSY here.
func openSQLiteFile(path string) (*sql.DB, error) {
	return sql.Open("sqlite", fmt.Sprintf("%s?_pragma=busy_timeout(%d)", path, lockTimeout.Milliseconds()))
}

// sqliteFile returns the on-disk path of db's main database, "" for in-memory.
// Another starting process may hold the file write-locked and busy_timeout is
// per connection, so the timeout is set on a pinned connection first.
func sqliteFile(ctx context.Context, db *sql.DB) (string, error) {
	locate := func() (string, error) {
		conn, err := db.Conn(ctx)
		if err != nil {
			return "", err
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.ExecContext(ctx, busyTimeoutPragma); err != nil {
			return "", err
		}
		var path string
		err = conn.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path)
		return path, err
	}
	path, err := locate()
	if err != nil {
		return "", fmt.Errorf("locate database file: %w", err)
	}
	return path, nil
}

// lockSQLite takes a cross-process migration lock for the SQLite file at path
// and returns its release. goose reads the schema version before it opens the
// migration transaction, so two starts could both try to apply; and goose's own
// writes cannot run under a BEGIN IMMEDIATE on the main file (they would block
// on it). So the lock lives in a sidecar SQLite database next to the file:
// BEGIN IMMEDIATE there is exclusive across processes and goroutines, works on
// every OS SQLite does, and is dropped by the OS if the holder dies.
func lockSQLite(ctx context.Context, path string) (func(), error) {
	ldb, err := openSQLiteFile(path + ".migrate-lock")
	if err != nil {
		return nil, err
	}
	conn, err := ldb.Conn(ctx)
	if err != nil {
		_ = ldb.Close()
		return nil, err
	}
	release := func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
		_ = conn.Close()
		_ = ldb.Close()
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// Driver names a supported database backend.
type Driver string

// Supported drivers.
const (
	SQLite   Driver = "sqlite"
	Postgres Driver = "postgres"
)

//go:embed sqlite/*.sql postgres/*.sql
var files embed.FS

// Run applies pending migrations for driver (SQLite or Postgres) and
// returns the instance id, creating it on first start.
func Run(ctx context.Context, db *sql.DB, driver Driver) (string, error) {
	var (
		dialect     goose.Dialect
		opts        []goose.ProviderOption
		insertQuery string
		selectQuery = "SELECT id FROM instance WHERE singleton = 1"
	)
	switch driver {
	case SQLite:
		dialect = goose.DialectSQLite3
		insertQuery = "INSERT INTO instance (singleton, id) VALUES (1, ?) ON CONFLICT DO NOTHING"
	case Postgres:
		dialect = goose.DialectPostgres
		locker, err := lock.NewPostgresSessionLocker()
		if err != nil {
			return "", fmt.Errorf("migrations: locker: %w", err)
		}
		opts = append(opts, goose.WithSessionLocker(locker))
		insertQuery = "INSERT INTO instance (singleton, id) VALUES (1, $1) ON CONFLICT DO NOTHING"
	default:
		return "", fmt.Errorf("migrations: unknown driver %q", driver)
	}
	sub, err := fs.Sub(files, string(driver))
	if err != nil {
		return "", fmt.Errorf("migrations: %w", err)
	}
	if driver == SQLite {
		// In-memory databases have no file, are private to one handle, and
		// need neither lock nor a second handle.
		path, err := sqliteFile(ctx, db)
		if err != nil {
			return "", fmt.Errorf("migrations: %w", err)
		}
		if path != "" {
			fdb, err := openSQLiteFile(path)
			if err != nil {
				return "", fmt.Errorf("migrations: %w", err)
			}
			defer func() { _ = fdb.Close() }()
			db = fdb
			release, err := lockSQLite(ctx, path)
			if err != nil {
				return "", fmt.Errorf("migrations: lock: %w", err)
			}
			defer release()
		}
	}
	p, err := goose.NewProvider(dialect, db, sub, opts...)
	if err != nil {
		return "", fmt.Errorf("migrations: %w", err)
	}
	if _, err := p.Up(ctx); err != nil {
		return "", fmt.Errorf("migrations: up: %w", err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("migrations: instance id: %w", err)
	}
	if _, err := db.ExecContext(ctx, insertQuery, id.String()); err != nil {
		return "", fmt.Errorf("migrations: instance row: %w", err)
	}
	var got string
	if err := db.QueryRowContext(ctx, selectQuery).Scan(&got); err != nil {
		return "", fmt.Errorf("migrations: read instance id: %w", err)
	}
	return got, nil
}
