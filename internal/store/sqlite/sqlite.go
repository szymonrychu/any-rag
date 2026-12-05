// Package sqlite implements store.Store on modernc.org/sqlite (no cgo).
//
// One connection serves the whole process: SQLite has a single writer, so a
// pool of one gives write ordering without SQLITE_BUSY inside the process;
// transactions start with BEGIN IMMEDIATE and busy_timeout covers other
// processes. WAL keeps readers of other processes unblocked.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/migrations"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

const busyTimeout = 30 * time.Second

// timeLayout is the format of every timestamp column (see the migration defaults).
const timeLayout = "2006-01-02T15:04:05.000Z"

// Store is the SQLite-backed store.Store.
type Store struct {
	db       *sql.DB
	instance rag.InstanceID
}

var _ store.Store = (*Store)(nil)

// Open opens (creating if needed) the database file at path and migrates it.
func Open(ctx context.Context, path string) (*Store, error) {
	db, err := sql.Open("sqlite", migrations.SQLiteDSN(path,
		"_pragma=journal_mode(WAL)",
		"_pragma=synchronous(NORMAL)",
		"_pragma=foreign_keys(1)",
		fmt.Sprintf("_pragma=busy_timeout(%d)", busyTimeout.Milliseconds()),
		"_txlock=immediate"))
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	id, err := migrations.Run(ctx, db, migrations.SQLite)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, instance: rag.InstanceID(id)}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// InstanceID returns the id of this database.
func (s *Store) InstanceID(context.Context) (rag.InstanceID, error) { return s.instance, nil }

// EnsureTenant creates the tenant when missing.
func (s *Store) EnsureTenant(ctx context.Context, id rag.TenantID) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO tenants (id, name) VALUES (?, ?) ON CONFLICT DO NOTHING", id, id)
	return err
}

// RegisterSpace records the space and returns its id.
func (s *Store) RegisterSpace(ctx context.Context, sp embed.Space, maxTokens int) (rag.SpaceID, error) {
	var id rag.SpaceID
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO embedding_spaces
			(space_key, provider, model, revision, dims, normalised, doc_prefix, query_prefix, max_tokens)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (space_key) DO NOTHING`,
			sp.Key(), sp.Provider, sp.Model, sp.Revision, sp.Dims, sp.Normalised, sp.DocPrefix, sp.QueryPrefix, maxTokens); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, "SELECT id FROM embedding_spaces WHERE space_key = ?", sp.Key()).Scan(&id)
	})
	return id, err
}

// ListCollections returns the tenant's collections ordered by name.
func (s *Store) ListCollections(ctx context.Context, p rag.Principal) ([]rag.Collection, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, name, space_id, fts_language, created_at FROM collections WHERE tenant_id = ? ORDER BY name", p.TenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []rag.Collection
	for rows.Next() {
		var c rag.Collection
		var at string
		if err := rows.Scan(&c.ID, &c.Name, &c.SpaceID, &c.FTSLanguage, &at); err != nil {
			return nil, err
		}
		if c.CreatedAt, err = time.Parse(timeLayout, at); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CreateCollection adds a collection bound to a registered space.
func (s *Store) CreateCollection(ctx context.Context, p rag.Principal, c rag.CollectionSpec, space rag.SpaceID) (rag.Collection, error) {
	lang := c.FTSLanguage
	if lang == "" {
		lang = "simple"
	}
	id, err := uuid.NewV7()
	if err != nil {
		return rag.Collection{}, err
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := collectionID(ctx, tx, p, c.Name); err == nil {
			return fmt.Errorf("collection %q: %w", c.Name, store.ErrExists)
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO collections (id, tenant_id, name, space_id, fts_language) VALUES (?, ?, ?, ?, ?)",
			id.String(), p.TenantID, c.Name, space, lang)
		return err
	})
	if err != nil {
		return rag.Collection{}, err
	}
	cols, err := s.ListCollections(ctx, p)
	if err != nil {
		return rag.Collection{}, err
	}
	for _, got := range cols {
		if got.ID == rag.CollectionID(id.String()) {
			return got, nil
		}
	}
	return rag.Collection{}, store.ErrNotFound
}

// DeleteCollection removes the collection and its documents.
func (s *Store) DeleteCollection(ctx context.Context, p rag.Principal, name string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		id, err := collectionID(ctx, tx, p, name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM documents WHERE tenant_id = ? AND collection_id = ?", p.TenantID, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM collections WHERE tenant_id = ? AND id = ?", p.TenantID, id)
		return err
	})
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// collectionID resolves a collection name within the principal's tenant.
func collectionID(ctx context.Context, q queryer, p rag.Principal, name string) (rag.CollectionID, error) {
	var id rag.CollectionID
	err := q.QueryRowContext(ctx, "SELECT id FROM collections WHERE tenant_id = ? AND name = ?", p.TenantID, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("collection %q: %w", name, store.ErrNotFound)
	}
	return id, err
}

// tx runs fn in one write transaction (BEGIN IMMEDIATE) and commits on nil.
func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
