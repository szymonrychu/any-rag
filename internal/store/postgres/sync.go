package postgres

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
// seq removed. The document delete runs first, so a tombstone revived
// meanwhile (deleted_at cleared) keeps its rows.
func (s *Store) GCTombstones(ctx context.Context, before time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `WITH gone AS (
			DELETE FROM documents WHERE deleted_at < $1 RETURNING tenant_id, id
		), dropped AS (
			DELETE FROM changes c USING gone g WHERE c.tenant_id = g.tenant_id AND c.document_id = g.id
			RETURNING c.tenant_id, c.collection_id, c.seq
		), horizon AS (
			UPDATE collections col SET gc_seq = GREATEST(col.gc_seq, h.seq)
			FROM (SELECT tenant_id, collection_id, max(seq) AS seq FROM dropped GROUP BY tenant_id, collection_id) h
			WHERE col.tenant_id = h.tenant_id AND col.id = h.collection_id RETURNING 1
		) SELECT count(*) FROM gone`, before).Scan(&n)
	return n, err
}

// SyncCursors returns the peer's cursors for the collection (0 when new).
func (s *Store) SyncCursors(ctx context.Context, p rag.Principal, peer, collection string) (pull, push int64, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT pull_cursor, push_cursor FROM sync_peers WHERE tenant_id = $1 AND remote_url = $2 AND collection = $3",
		p.TenantID, peer, collection).Scan(&pull, &push)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return pull, push, err
}

// SetSyncCursors stores the peer's cursors for the collection.
func (s *Store) SetSyncCursors(ctx context.Context, p rag.Principal, peer, collection string, pull, push int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sync_peers (tenant_id, remote_url, collection, pull_cursor, push_cursor) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (tenant_id, remote_url, collection) DO UPDATE SET pull_cursor = excluded.pull_cursor, push_cursor = excluded.push_cursor, updated_at = now()`,
		p.TenantID, peer, collection, pull, push)
	return err
}

// SyncedPaths returns the paths of the collection's live documents whose last
// version a pull from source wrote.
func (s *Store) SyncedPaths(ctx context.Context, p rag.Principal, collection, source string) ([]string, error) {
	return store.Strings(s.db.QueryContext(ctx, `SELECT d.path FROM documents d JOIN collections c ON c.tenant_id = d.tenant_id AND c.id = d.collection_id
		WHERE d.tenant_id = $1 AND c.name = $2 AND d.sync_source = $3 AND d.deleted_at IS NULL ORDER BY d.path`, p.TenantID, collection, source))
}
