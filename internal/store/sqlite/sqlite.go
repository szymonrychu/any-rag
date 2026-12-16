// Package sqlite implements store.Store on modernc.org/sqlite (no cgo).
//
// One write connection plus a read-only pool serve the process: SQLite has a
// single writer, so a write pool of one gives write ordering without
// SQLITE_BUSY inside the process; transactions start with BEGIN IMMEDIATE and
// busy_timeout covers other processes. Pure reads use the read-only pool so
// they never queue behind the write connection (WAL allows concurrent readers).
// Both pools open the same file, so in-memory databases are rejected.
//
// Vectors live in the embeddings table (float32 BLOBs) and in one sqlite-vec
// vec0 table per embedding space, which answers KNN by default; BruteForce
// scans the BLOBs in Go instead.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/migrations"
	"github.com/szymonrychu/any-rag/internal/oidcsession"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

const busyTimeout = 30 * time.Second

// Store is the SQLite-backed store.Store.
type Store struct {
	*store.Jobs
	*store.GraphSQL
	*store.MetaSQL
	sessions   *store.SessionsSQL
	rw         *sql.DB // single write connection
	ro         *sql.DB // read-only pool for pure reads
	instance   rag.InstanceID
	bruteForce bool
}

// Option configures Open.
type Option func(*Store)

// BruteForce answers KNN with an exact Go scan over the stored vectors instead
// of vec0: faster while the vectors fit in memory (M00 spike), and the oracle
// the vec0 index is tested against.
func BruteForce() Option { return func(s *Store) { s.bruteForce = true } }

var _ store.Store = (*Store)(nil)

// Open opens (creating if needed) the database file at path and migrates it.
func Open(ctx context.Context, path string, opts ...Option) (*Store, error) {
	if inMemory(path) {
		return nil, fmt.Errorf("open sqlite %q: in-memory databases are not supported (the read and write pools would see different databases)", path)
	}
	base := []string{
		"_pragma=foreign_keys(1)",
		fmt.Sprintf("_pragma=busy_timeout(%d)", busyTimeout.Milliseconds()),
	}
	rwParams := append(slices.Clone(base), "_pragma=journal_mode(WAL)", "_pragma=synchronous(NORMAL)", "_txlock=immediate")
	rw, err := sql.Open("sqlite", migrations.SQLiteDSN(path, rwParams...))
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	rw.SetMaxOpenConns(1)
	id, err := migrations.Run(ctx, rw, migrations.SQLite)
	if err != nil {
		_ = rw.Close()
		return nil, err
	}
	// WAL is a property of the database file, already set by the write pool.
	ro, err := sql.Open("sqlite", migrations.SQLiteDSN(path, append(slices.Clone(base), "_pragma=query_only(1)")...))
	if err != nil {
		_ = rw.Close()
		return nil, fmt.Errorf("open sqlite %q read-only: %w", path, err)
	}
	s := &Store{Jobs: store.NewJobs(rw, jobsDialect), GraphSQL: store.NewGraph(rw, ro, store.GraphDialect{Rewrite: jobsDialect.Rewrite, AddChange: addChange}),
		MetaSQL: store.NewMeta(rw, ro, metaDialect), sessions: store.NewSessions(rw, ro, jobsDialect.Rewrite), rw: rw, ro: ro, instance: rag.InstanceID(id)}
	for _, o := range opts {
		o(s)
	}
	return s, nil
}

// jobsDialect claims under the single write connection (BEGIN IMMEDIATE
// semantics, so no SKIP LOCKED is needed) and keeps timestamps as UTC text;
// wake-up hints stay in-process (one process owns the file).
var jobsDialect = store.JobsDialect{
	Rewrite: strings.NewReplacer(
		"{now}", `strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`,
		"{later}", `strftime('%Y-%m-%dT%H:%M:%fZ', 'now', ?)`,
		"{json}", "?",
		"{ts}", "?",
		"{edge_ms}", "edges.updated_at",
		"{groups}", "SELECT value FROM json_each(?)").Replace,
	Duration: func(d time.Duration) any { return fmt.Sprintf("%+.3f seconds", d.Seconds()) },
}

// metaDialect reads JSON columns as text and a key through json_extract with a
// quoted path (keys are limited to characters that need no escaping).
var metaDialect = store.MetaDialect{
	Rewrite:   jobsDialect.Rewrite,
	AddChange: addChange,
	Text:      func(col string) string { return "d." + col },
	Get:       func(col string) string { return "json_extract(d." + col + ", ?)" },
	KeyArg:    func(key string) string { return `$."` + key + `"` },
}

// inMemory reports whether path names an in-memory database.
func inMemory(path string) bool {
	return strings.Contains(path, ":memory:") || strings.Contains(path, "mode=memory")
}

// Sessions is the store of the web UI's browser sessions.
func (s *Store) Sessions() oidcsession.Store { return s.sessions }

// Close closes both pools.
func (s *Store) Close() error { return errors.Join(s.ro.Close(), s.rw.Close()) }

// InstanceID returns the id of this database.
func (s *Store) InstanceID(context.Context) (rag.InstanceID, error) { return s.instance, nil }

// EnsureTenant creates the tenant when missing.
func (s *Store) EnsureTenant(ctx context.Context, id rag.TenantID) error {
	_, err := s.rw.ExecContext(ctx, "INSERT INTO tenants (id, name) VALUES (?, ?) ON CONFLICT DO NOTHING", id, id)
	return err
}

// RegisterSpace records the space, ensures its vec0 table and returns its id.
func (s *Store) RegisterSpace(ctx context.Context, sp embed.Space, maxTokens int) (rag.SpaceID, error) {
	var id rag.SpaceID
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO embedding_spaces
			(space_key, provider, model, revision, dims, normalised, doc_prefix, query_prefix, max_tokens)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (space_key) DO NOTHING`,
			sp.Key(), sp.Provider, sp.Model, sp.Revision, sp.Dims, sp.Normalised, sp.DocPrefix, sp.QueryPrefix, maxTokens); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT id FROM embedding_spaces WHERE space_key = ?", sp.Key()).Scan(&id); err != nil {
			return err
		}
		return ensureVecTable(ctx, tx, id, sp.Dims)
	})
	return id, err
}

// ListCollections returns the tenant's collections ordered by name.
func (s *Store) ListCollections(ctx context.Context, p rag.Principal) ([]rag.Collection, error) {
	rows, err := s.ro.QueryContext(ctx,
		"SELECT "+collectionColumns+" FROM collections WHERE tenant_id = ? ORDER BY name", p.TenantID)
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
		if _, err := getCollection(ctx, tx, p, c.Name); err == nil {
			return fmt.Errorf("collection %q: %w", c.Name, rag.ErrExists)
		} else if !errors.Is(err, rag.ErrNotFound) {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO collections (id, tenant_id, name, space_id, fts_language) VALUES (?, ?, ?, ?, ?)",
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
		if _, err := tx.ExecContext(ctx, "DELETE FROM documents WHERE tenant_id = ? AND collection_id = ?", p.TenantID, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM collections WHERE tenant_id = ? AND id = ?", p.TenantID, id)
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
	var at string
	if err := sc.Scan(&c.ID, &c.Name, &c.SpaceID, &c.FTSLanguage, &at); err != nil {
		return rag.Collection{}, err
	}
	var err error
	c.CreatedAt, err = time.Parse(store.TimeLayout, at)
	return c, err
}

// getCollection loads a collection by name within the principal's tenant.
func getCollection(ctx context.Context, q queryer, p rag.Principal, name string) (rag.Collection, error) {
	c, err := scanCollection(q.QueryRowContext(ctx,
		"SELECT "+collectionColumns+" FROM collections WHERE tenant_id = ? AND name = ?", p.TenantID, name))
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

// tx runs fn in one write transaction (BEGIN IMMEDIATE) and commits on nil.
func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.rw.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
