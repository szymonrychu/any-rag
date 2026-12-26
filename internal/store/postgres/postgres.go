// Package postgres implements store.Store on PostgreSQL through pgx: a pgxpool
// behind the database/sql stdlib adapter, so the migrator and the store share
// one handle type.
//
// Vectors are stored in one embeddings table with an untyped halfvec column;
// each embedding space gets a partial HNSW index on its rows.
package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib" // also registers the "pgx" driver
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
	pool     *pgxpool.Pool
	stop     context.CancelFunc // ends the job listener
	instance rag.InstanceID
}

var _ store.Store = (*Store)(nil)

// Open connects to the database at url (a postgres:// URL or keyword DSN) and
// migrates it. The pool holds at most maxConns connections and a wait for one
// ends after acquireTimeout. Zero maxConns keeps pgxpool's default, zero
// acquireTimeout leaves the wait to the caller's context.
func Open(ctx context.Context, url string, maxConns int, acquireTimeout time.Duration) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	if maxConns > 0 {
		cfg.MaxConns = int32(min(maxConns, math.MaxInt32)) //nolint:gosec // bounded by min
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	db := sql.OpenDB(connector{stdlib.GetPoolConnector(pool), acquireTimeout})
	db.SetMaxIdleConns(0) // idle connections belong to the pgxpool
	id, err := migrations.Run(ctx, db, migrations.Postgres)
	if err != nil {
		_ = db.Close()
		pool.Close()
		return nil, err
	}
	life, stop := context.WithCancel(context.WithoutCancel(ctx))
	jobs := jobsDialect
	// The listener pins a connection, so Close must end it: the pool waits for
	// every connection to come back.
	jobs.Listen = func(ctx context.Context, db *sql.DB, wake chan<- struct{}) error {
		ctx, cancel := context.WithCancel(ctx)
		context.AfterFunc(life, cancel)
		return listen(ctx, db, wake)
	}
	return &Store{Jobs: store.NewJobs(db, jobs), GraphSQL: store.NewGraph(db, db, store.GraphDialect{Rewrite: jobsDialect.Rewrite, AddChange: addChange}),
		MetaSQL: store.NewMeta(db, db, metaDialect), sessions: store.NewSessions(db, db, jobsDialect.Rewrite), db: db, pool: pool, stop: stop, instance: rag.InstanceID(id)}, nil
}

// connector bounds the wait for a pooled connection, which database/sql has
// no setting for.
type connector struct {
	driver.Connector
	timeout time.Duration
}

// Connect acquires a connection from the pool within the timeout.
func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	return c.Connector.Connect(ctx)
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

// Close ends the job listener and closes the connection pool.
func (s *Store) Close() error {
	s.stop()
	err := s.db.Close()
	s.pool.Close()
	return err
}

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
