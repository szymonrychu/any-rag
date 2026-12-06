package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

var backupDialect = store.BackupDialect{
	Name: "postgres",
	Param: func(i int, k store.Kind) string {
		switch k {
		case store.JSON:
			return fmt.Sprintf("$%d::jsonb", i)
		case store.Vector:
			return fmt.Sprintf("$%d::halfvec", i)
		}
		return fmt.Sprintf("$%d", i)
	},
	Select: func(quoted string, k store.Kind) string {
		if k == store.JSON || k == store.Vector {
			return quoted + "::text"
		}
		return quoted
	},
	Time: func(t time.Time) any { return t },
	Vector: func(v []float32) any {
		parts := make([]string, len(v))
		for i, f := range v {
			parts[i] = strconv.FormatFloat(float64(f), 'g', -1, 32)
		}
		return "[" + strings.Join(parts, ",") + "]"
	},
	Overriding: "OVERRIDING SYSTEM VALUE",
}

// ExportBackup reads every table in one repeatable-read snapshot.
func (s *Store) ExportBackup(ctx context.Context, emit func(string, map[string]any) error) (store.BackupMeta, error) {
	meta := store.BackupMeta{Dialect: backupDialect.Name}
	err := s.inTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "SELECT id FROM instance").Scan(&meta.InstanceID); err != nil {
			return err
		}
		var err error
		if meta.SchemaVersion, err = store.SchemaVersion(ctx, tx); err != nil {
			return err
		}
		return store.ExportTables(ctx, tx, backupDialect, emit)
	})
	return meta, err
}

// ImportBackup replaces the whole database in one transaction: the per-space
// HNSW indexes are dropped with the rows and rebuilt per imported space, the
// identity sequences restart after the imported ids and chunks.tsv is
// generated on insert.
func (s *Store) ImportBackup(ctx context.Context, replace bool, next func() (string, map[string]any, error)) error {
	var instance rag.InstanceID
	err := s.tx(ctx, func(tx *sql.Tx) error {
		// One statement locks every backup table in one order, so a writer
		// cannot deadlock with the wipe and a pending commit is seen by the
		// emptiness check.
		if _, err := tx.ExecContext(ctx, "LOCK TABLE "+strings.Join(store.BackupTableNames(), ", ")+" IN ACCESS EXCLUSIVE MODE"); err != nil {
			return err
		}
		if !replace {
			if err := store.RequireEmpty(ctx, tx); err != nil {
				return err
			}
		}
		idx, err := store.Strings(tx.QueryContext(ctx,
			`SELECT indexname FROM pg_indexes WHERE schemaname = current_schema() AND indexname LIKE 'embeddings\_hnsw\_%'`))
		if err != nil {
			return err
		}
		for _, name := range idx {
			if _, err := tx.ExecContext(ctx, "DROP INDEX "+name); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "TRUNCATE "+strings.Join(store.BackupTableNames(), ", ")+" RESTART IDENTITY"); err != nil {
			return err
		}
		if err := store.ImportRows(ctx, tx, backupDialect, next); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT id FROM instance").Scan(&instance); err != nil {
			return fmt.Errorf("import: the archive has no instance row: %w", rag.ErrInvalid)
		}
		for _, t := range store.BackupTables {
			if t.Identity == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("SELECT setval(pg_get_serial_sequence('%[1]s', '%[2]s'), COALESCE(MAX(%[2]s), 0) + 1, false) FROM %[1]s",
				t.Name, t.Identity)); err != nil {
				return err
			}
		}
		spaces, err := store.SpaceDims(ctx, tx)
		if err != nil {
			return err
		}
		for id, dims := range spaces {
			if err := ensureIndex(ctx, tx, id, dims); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		s.instance = instance
	}
	return err
}

// IsEmpty reports whether no tenant holds a collection or a document.
func (s *Store) IsEmpty(ctx context.Context) (bool, error) { return store.IsEmpty(ctx, s.db) }
