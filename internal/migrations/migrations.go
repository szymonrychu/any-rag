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
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// lockTimeout bounds how long a SQLite start waits for another migrator.
const lockTimeout = 60 * time.Second

// openSQLiteFile opens path as its own handle whose every pooled connection has
// busy_timeout set (so a writer outside the migrator never surfaces SQLITE_BUSY)
// and foreign_keys as given. The path goes into a file: URI, escaped so a name
// holding ?, # or % still opens that file; a Windows path becomes /C:/dir/f.db.
func openSQLiteFile(path string, foreignKeys bool) (*sql.DB, error) {
	p := filepath.ToSlash(path)
	if v := filepath.VolumeName(path); len(v) == 2 && v[1] == ':' {
		p = "/" + p // drive letter: /C:/dir/f.db; a UNC //host/share path stays as is
	}
	fk := 0
	if foreignKeys {
		fk = 1
	}
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(%d)&_pragma=foreign_keys(%d)",
		(&url.URL{Path: p}).EscapedPath(), lockTimeout.Milliseconds(), fk)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	return db, nil
}

// isBusy reports whether err is SQLite's SQLITE_BUSY / SQLITE_LOCKED.
func isBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked")
}

// sqliteFile returns the on-disk path of db's main database ("" for in-memory)
// and whether the caller's connections enforce foreign keys. The caller's
// connection may carry no busy_timeout, and the query needs the schema lock, so
// while another process migrates it can hit SQLITE_BUSY; it is retried with
// backoff for up to lockTimeout instead of setting a pragma on the caller's pool.
func sqliteFile(ctx context.Context, db *sql.DB) (path string, foreignKeys bool, err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return "", false, fmt.Errorf("caller connection: %w", err)
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(lockTimeout)
	for delay := time.Millisecond; ; delay = min(delay*2, 100*time.Millisecond) {
		err = conn.QueryRowContext(ctx, `SELECT
			(SELECT file FROM pragma_database_list WHERE name = 'main'),
			(SELECT foreign_keys FROM pragma_foreign_keys)`).Scan(&path, &foreignKeys)
		if !isBusy(err) || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return "", false, ctx.Err()
		case <-time.After(delay):
		}
	}
	if err != nil {
		return "", false, fmt.Errorf("locate database file: %w", err)
	}
	return path, foreignKeys, nil
}

// lockSQLite takes a cross-process migration lock for the SQLite file at path
// and returns its release. goose reads the schema version before it opens the
// migration transaction, so two starts could both try to apply; and goose's own
// writes cannot run under a BEGIN IMMEDIATE on the main file (they would block
// on it). So the lock lives in a sidecar SQLite database next to the file:
// BEGIN IMMEDIATE there is exclusive across processes and goroutines, works on
// every OS SQLite does, and is dropped by the OS if the holder dies.
func lockSQLite(ctx context.Context, path string) (func(), error) {
	ldb, err := openSQLiteFile(path+".migrate-lock", false)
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
	id, err := run(ctx, db, driver)
	if err != nil {
		return "", fmt.Errorf("migrations: %w", err)
	}
	return id, nil
}

func run(ctx context.Context, db *sql.DB, driver Driver) (string, error) {
	migrator := db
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
			return "", fmt.Errorf("locker: %w", err)
		}
		opts = append(opts, goose.WithSessionLocker(locker))
		insertQuery = "INSERT INTO instance (singleton, id) VALUES (1, $1) ON CONFLICT DO NOTHING"
	default:
		return "", fmt.Errorf("unknown driver %q", driver)
	}
	sub, err := fs.Sub(files, string(driver))
	if err != nil {
		return "", fmt.Errorf("embedded %s migrations: %w", driver, err)
	}
	if driver == SQLite {
		// In-memory databases have no file, are private to one handle, and
		// need neither lock nor a second handle. A file database migrates
		// through a private handle so the caller's pool is left untouched.
		path, fk, err := sqliteFile(ctx, db)
		if err != nil {
			return "", err
		}
		if path != "" {
			mdb, err := openSQLiteFile(path, fk)
			if err != nil {
				return "", fmt.Errorf("private handle: %w", err)
			}
			defer func() { _ = mdb.Close() }()
			migrator = mdb
			release, err := lockSQLite(ctx, path)
			if err != nil {
				return "", fmt.Errorf("lock: %w", err)
			}
			defer release()
		}
	}
	p, err := goose.NewProvider(dialect, migrator, sub, opts...)
	if err != nil {
		return "", fmt.Errorf("goose provider: %w", err)
	}
	if _, err := p.Up(ctx); err != nil {
		return "", fmt.Errorf("up: %w", err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("instance id: %w", err)
	}
	if _, err := migrator.ExecContext(ctx, insertQuery, id.String()); err != nil {
		return "", fmt.Errorf("instance row: %w", err)
	}
	var got string
	if err := migrator.QueryRowContext(ctx, selectQuery).Scan(&got); err != nil {
		return "", fmt.Errorf("read instance id: %w", err)
	}
	return got, nil
}
