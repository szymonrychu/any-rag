package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

var backupDialect = store.BackupDialect{
	Name:   "sqlite",
	Param:  func(int, store.Kind) string { return "?" },
	Select: func(quoted string, _ store.Kind) string { return quoted },
	Time:   func(t time.Time) any { return t.Format(store.TimeLayout) },
	Vector: func(v []float32) any { return encodeVector(v) },
}

// ExportBackup reads every table in one read transaction (a WAL snapshot).
func (s *Store) ExportBackup(ctx context.Context, emit func(string, map[string]any) error) (store.BackupMeta, error) {
	meta := store.BackupMeta{Dialect: backupDialect.Name}
	tx, err := s.ro.BeginTx(ctx, nil)
	if err != nil {
		return meta, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := tx.QueryRowContext(ctx, "SELECT id FROM instance").Scan(&meta.InstanceID); err != nil {
		return meta, err
	}
	if meta.SchemaVersion, err = store.SchemaVersion(ctx, tx); err != nil {
		return meta, err
	}
	return meta, store.ExportTables(ctx, tx, backupDialect, emit)
}

// ImportBackup replaces the whole database in one write transaction: the vec0
// tables are dropped with the rows and rebuilt per imported space; chunks_fts
// follows the chunks through its triggers.
func (s *Store) ImportBackup(ctx context.Context, replace bool, next func() (string, map[string]any, error)) error {
	var instance rag.InstanceID
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if !replace {
			if err := store.RequireEmpty(ctx, tx); err != nil {
				return err
			}
		}
		vecs, err := store.Strings(tx.QueryContext(ctx, `SELECT name FROM sqlite_master
			WHERE type = 'table' AND name LIKE 'vec\_space\_%' ESCAPE '\' AND sql LIKE 'CREATE VIRTUAL TABLE%'`))
		if err != nil {
			return err
		}
		for _, t := range vecs {
			if _, err := tx.ExecContext(ctx, "DROP TABLE "+t); err != nil {
				return err
			}
		}
		for _, t := range slices.Backward(store.BackupTables) {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+t.Name); err != nil {
				return err
			}
		}
		// AUTOINCREMENT counters restart from the imported rows.
		if _, err := tx.ExecContext(ctx, "DELETE FROM sqlite_sequence"); err != nil {
			return err
		}
		if err := store.ImportRows(ctx, tx, backupDialect, next); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT id FROM instance").Scan(&instance); err != nil {
			return fmt.Errorf("import: the archive has no instance row: %w", rag.ErrInvalid)
		}
		return rebuildVecTables(ctx, tx)
	})
	if err == nil {
		s.instance = instance
	}
	return err
}

func rebuildVecTables(ctx context.Context, tx *sql.Tx) error {
	spaces, err := store.SpaceDims(ctx, tx)
	if err != nil {
		return err
	}
	for id, dims := range spaces {
		if err := ensureVecTable(ctx, tx, id, dims); err != nil {
			return err
		}
	}
	return nil
}

// IsEmpty reports whether no tenant holds a collection or a document.
func (s *Store) IsEmpty(ctx context.Context) (bool, error) { return store.IsEmpty(ctx, s.ro) }
