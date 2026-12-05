package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// GCTombstones removes documents deleted before the cutoff, in every tenant,
// with their feed entries, raising each collection's gc_seq to the highest
// seq removed (deleted_at uses store.TimeLayout, so text order is time order).
func (s *Store) GCTombstones(ctx context.Context, before time.Time) (int, error) {
	cut := before.UTC().Format(store.TimeLayout)
	var n int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE collections SET gc_seq = max(gc_seq, coalesce((SELECT max(c.seq) FROM changes c
			JOIN documents d ON d.tenant_id = c.tenant_id AND d.id = c.document_id
			WHERE c.tenant_id = collections.tenant_id AND c.collection_id = collections.id AND d.deleted_at < ?1), 0))`, cut); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM changes WHERE EXISTS (SELECT 1 FROM documents d
			WHERE d.tenant_id = changes.tenant_id AND d.id = changes.document_id AND d.deleted_at < ?1)`, cut); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM documents WHERE deleted_at < ?1", cut)
		if err == nil {
			n, err = res.RowsAffected()
		}
		return err
	})
	return int(n), err
}

// SyncCursors returns the peer's cursors for the collection (0 when new).
func (s *Store) SyncCursors(ctx context.Context, p rag.Principal, peer, collection string) (pull, push int64, err error) {
	err = s.ro.QueryRowContext(ctx, "SELECT pull_cursor, push_cursor FROM sync_peers WHERE tenant_id = ? AND remote_url = ? AND collection = ?",
		p.TenantID, peer, collection).Scan(&pull, &push)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return pull, push, err
}

// SetSyncCursors stores the peer's cursors for the collection.
func (s *Store) SetSyncCursors(ctx context.Context, p rag.Principal, peer, collection string, pull, push int64) error {
	_, err := s.rw.ExecContext(ctx, `INSERT INTO sync_peers (tenant_id, remote_url, collection, pull_cursor, push_cursor, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (tenant_id, remote_url, collection) DO UPDATE SET pull_cursor = excluded.pull_cursor, push_cursor = excluded.push_cursor, updated_at = excluded.updated_at`,
		p.TenantID, peer, collection, pull, push, now())
	return err
}

// SyncedPaths returns the paths of the collection's live documents whose last
// version a pull from source wrote.
func (s *Store) SyncedPaths(ctx context.Context, p rag.Principal, collection, source string) ([]string, error) {
	return store.Strings(s.ro.QueryContext(ctx, `SELECT d.path FROM documents d JOIN collections c ON c.tenant_id = d.tenant_id AND c.id = d.collection_id
		WHERE d.tenant_id = ? AND c.name = ? AND d.sync_source = ? AND d.deleted_at IS NULL ORDER BY d.path`, p.TenantID, collection, source))
}
