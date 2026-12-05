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

// lockSQLite takes a cross-process migration lock for the SQLite file behind db
// and returns its release. goose reads the schema version before it opens the
// migration transaction, so two starts could both try to apply; and goose's own
// writes cannot run under a BEGIN IMMEDIATE on the main file (they would block
// on it). So the lock lives in a sidecar SQLite database next to the file:
// BEGIN IMMEDIATE there is exclusive across processes and goroutines, works on
// every OS SQLite does, and is dropped by the OS if the holder dies. In-memory
// databases have no file, are private to one handle, and need no lock.
func lockSQLite(ctx context.Context, db *sql.DB) (func(), error) {
	// Locating the file reads the main database, which another starting process
	// may hold write-locked; busy_timeout is per connection, so set it on the
	// pinned connection before the first statement touches the file.
	var path string
	mc, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("locate database file: %w", err)
	}
	defer func() { _ = mc.Close() }()
	if _, err := mc.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", lockTimeout.Milliseconds())); err != nil {
		return nil, fmt.Errorf("locate database file: %w", err)
	}
	err = mc.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path)
	if err != nil {
		return nil, fmt.Errorf("locate database file: %w", err)
	}
	if path == "" {
		return func() {}, nil
	}
	ldb, err := sql.Open("sqlite", path+".migrate-lock")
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
	for _, q := range []string{fmt.Sprintf("PRAGMA busy_timeout = %d", lockTimeout.Milliseconds()), "BEGIN IMMEDIATE"} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			release()
			return nil, err
		}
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
	p, err := goose.NewProvider(dialect, db, sub, opts...)
	if err != nil {
		return "", fmt.Errorf("migrations: %w", err)
	}
	if driver == SQLite {
		release, err := lockSQLite(ctx, db)
		if err != nil {
			return "", fmt.Errorf("migrations: lock: %w", err)
		}
		defer release()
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
