// Package migrations applies the embedded goose migrations at startup.
//
// Migrations are forward-only: files carry no Down section. Postgres runs under
// a session advisory lock so concurrent replicas migrate one at a time; SQLite
// serialises through its single writer lock and busy_timeout.
package migrations

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"sync"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// sqliteMu serialises in-process SQLite migrations: goose reads the version
// before it opens the migration transaction, so two starts can both try to apply.
var sqliteMu sync.Mutex

//go:embed sqlite/*.sql postgres/*.sql
var files embed.FS

// Run applies pending migrations for driver ("sqlite" or "postgres") and
// returns the instance id, creating it on first start.
func Run(ctx context.Context, db *sql.DB, driver string) (string, error) {
	var (
		dialect     goose.Dialect
		opts        []goose.ProviderOption
		insertQuery string
		selectQuery = "SELECT id FROM instance WHERE singleton = 1"
	)
	switch driver {
	case "sqlite":
		dialect = goose.DialectSQLite3
		insertQuery = "INSERT INTO instance (singleton, id) VALUES (1, ?) ON CONFLICT DO NOTHING"
	case "postgres":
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
	sub, err := fs.Sub(files, driver)
	if err != nil {
		return "", fmt.Errorf("migrations: %w", err)
	}
	p, err := goose.NewProvider(dialect, db, sub, opts...)
	if err != nil {
		return "", fmt.Errorf("migrations: %w", err)
	}
	if driver == "sqlite" {
		sqliteMu.Lock()
		defer sqliteMu.Unlock()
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
