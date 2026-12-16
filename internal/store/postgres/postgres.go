// Package postgres implements store.Store on PostgreSQL through pgx (database/sql
// stdlib adapter, so the migrator and the store share one handle type).
//
// Vectors are stored in one embeddings table with an untyped halfvec column;
// each embedding space gets a partial HNSW index on its rows.
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" driver
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/migrations"
	"github.com/szymonrychu/any-rag/internal/oidcsession"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// Store is the Postgres-backed store.Store.
type Store struct {
	*store.Jobs
	*store.GraphSQL
	*store.MetaSQL
	sessions *store.SessionsSQL
	db       *sql.DB
	instance rag.InstanceID
}

var _ store.Store = (*Store)(nil)

// Open connects to the database at url (a postgres:// URL or keyword DSN) and migrates it.
func Open(ctx context.Context, url string) (*Store, error) {
	db, err := sql.Open("pgx", url)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	id, err := migrations.Run(ctx, db, migrations.Postgres)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{Jobs: store.NewJobs(db, jobsDialect), GraphSQL: store.NewGraph(db, db, store.GraphDialect{Rewrite: jobsDialect.Rewrite, AddChange: addChange}),
		MetaSQL: store.NewMeta(db, db, metaDialect), sessions: store.NewSessions(db, db, jobsDialect.Rewrite), db: db, instance: rag.InstanceID(id)}, nil
}

// metaDialect reads jsonb columns as text and a key with ->>.
var metaDialect = store.MetaDialect{
	Rewrite:   jobsDialect.Rewrite,
	AddChange: addChange,
	Text:      func(col string) string { return "d." + col + "::text" },
	Get:       func(col string) string { return "(d." + col + " ->> CAST(? AS text))" },
	KeyArg:    func(key string) string { return key },
	Lock:      " FOR UPDATE OF d",
	Collate:   ` COLLATE "C"`,
}

// Sessions is the store of the web UI's browser sessions.
func (s *Store) Sessions() oidcsession.Store { return s.sessions }

// Close closes the connection pool.
func (s *Store) Close() error { return s.db.Close() }

// InstanceID returns the id of this database.
func (s *Store) InstanceID(context.Context) (rag.InstanceID, error) { return s.instance, nil }

// EnsureTenant creates the tenant when missing.
func (s *Store) EnsureTenant(ctx context.Context, id rag.TenantID) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO tenants (id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING", id)
	return err
}

// RegisterSpace records the space, ensures its HNSW index and returns its id.
func (s *Store) RegisterSpace(ctx context.Context, sp embed.Space, maxTokens int) (rag.SpaceID, error) {
	var id rag.SpaceID
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO embedding_spaces
			(space_key, provider, model, revision, dims, normalised, doc_prefix, query_prefix, max_tokens)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (space_key) DO NOTHING`,
			sp.Key(), sp.Provider, sp.Model, sp.Revision, sp.Dims, sp.Normalised, sp.DocPrefix, sp.QueryPrefix, maxTokens); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT id FROM embedding_spaces WHERE space_key = $1", sp.Key()).Scan(&id); err != nil {
			return err
		}
		return ensureIndex(ctx, tx, id, sp.Dims)
	})
	return id, err
}

// ListCollections returns the tenant's collections ordered by name.
func (s *Store) ListCollections(ctx context.Context, p rag.Principal) ([]rag.Collection, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+collectionColumns+" FROM collections WHERE tenant_id = $1 ORDER BY name", p.TenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []rag.Collection
	for rows.Next() {
		c, err := scanCollection(rows)
		if err != nil {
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
	var created rag.Collection
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if err := checkLanguage(ctx, tx, lang); err != nil {
			return err
		}
		if _, err := getCollection(ctx, tx, p, c.Name); err == nil {
			return fmt.Errorf("collection %q: %w", c.Name, rag.ErrExists)
		} else if !errors.Is(err, rag.ErrNotFound) {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO collections (id, tenant_id, name, space_id, fts_language) VALUES ($1, $2, $3, $4, $5)",
			id.String(), p.TenantID, c.Name, space, lang)
		if err != nil {
			return err
		}
		created, err = getCollection(ctx, tx, p, c.Name)
		return err
	})
	return created, err
}

// DeleteCollection removes the collection and its documents.
func (s *Store) DeleteCollection(ctx context.Context, p rag.Principal, name string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		id, err := collectionID(ctx, tx, p, name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM documents WHERE tenant_id = $1 AND collection_id = $2", p.TenantID, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM collections WHERE tenant_id = $1 AND id = $2", p.TenantID, id)
		return err
	})
}

// queryer is satisfied by *sql.DB and *sql.Tx.
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

const collectionColumns = "id, name, space_id, fts_language, created_at"

type scanner interface{ Scan(...any) error }

func scanCollection(sc scanner) (rag.Collection, error) {
	var c rag.Collection
	if err := sc.Scan(&c.ID, &c.Name, &c.SpaceID, &c.FTSLanguage, &c.CreatedAt); err != nil {
		return rag.Collection{}, err
	}
	c.CreatedAt = c.CreatedAt.UTC()
	return c, nil
}

// getCollection loads a collection by name within the principal's tenant.
func getCollection(ctx context.Context, q queryer, p rag.Principal, name string) (rag.Collection, error) {
	c, err := scanCollection(q.QueryRowContext(ctx,
		"SELECT "+collectionColumns+" FROM collections WHERE tenant_id = $1 AND name = $2", p.TenantID, name))
	if errors.Is(err, sql.ErrNoRows) {
		return rag.Collection{}, fmt.Errorf("collection %q: %w", name, rag.ErrNotFound)
	}
	return c, err
}

// collectionID resolves a collection name within the principal's tenant.
func collectionID(ctx context.Context, q queryer, p rag.Principal, name string) (rag.CollectionID, error) {
	c, err := getCollection(ctx, q, p, name)
	return c.ID, err
}

// tx runs fn in one transaction and commits on nil.
func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	return s.inTx(ctx, nil, fn)
}

// readTx runs fn in one read-only transaction.
func (s *Store) readTx(ctx context.Context, fn func(*sql.Tx) error) error {
	return s.inTx(ctx, &sql.TxOptions{ReadOnly: true}, fn)
}

func (s *Store) inTx(ctx context.Context, opts *sql.TxOptions, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func now() time.Time { return time.Now().UTC() }
