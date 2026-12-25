package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// SetCollectionSpace rebinds the collection and marks its live documents pending.
func (s *Store) SetCollectionSpace(ctx context.Context, p rag.Principal, name string, space rag.SpaceID) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		id, err := collectionID(ctx, tx, p, name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE collections SET space_id = ? WHERE tenant_id = ? AND id = ?", space, p.TenantID, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE documents SET status = ? WHERE tenant_id = ? AND collection_id = ? AND deleted_at IS NULL",
			store.StatusPending, p.TenantID, id)
		return err
	})
}

// MissingEmbeddings lists chunk hashes of the collection without an embedding in its space.
func (s *Store) MissingEmbeddings(ctx context.Context, p rag.Principal, collection, after string, limit int) ([]rag.Chunk, error) {
	rows, err := s.ro.QueryContext(ctx, `SELECT c.chunk_hash, MIN(c.heading_path), MIN(c.text) FROM chunks c
		JOIN documents d ON d.tenant_id = c.tenant_id AND d.id = c.document_id
		JOIN collections col ON col.tenant_id = d.tenant_id AND col.id = d.collection_id
		WHERE c.tenant_id = ? AND col.name = ? AND d.deleted_at IS NULL AND d.status <> 'failed'
		AND c.chunk_hash > ?
		AND NOT EXISTS (SELECT 1 FROM embeddings e WHERE e.tenant_id = c.tenant_id AND e.space_id = col.space_id AND e.chunk_hash = c.chunk_hash)
		GROUP BY c.chunk_hash ORDER BY c.chunk_hash LIMIT ?`, p.TenantID, collection, after, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []rag.Chunk
	for rows.Next() {
		var c rag.Chunk
		if err := rows.Scan(&c.ChunkHash, &c.HeadingPath, &c.Text); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// FailChunk marks failed the pending documents of the collection that hold the chunk hash.
func (s *Store) FailChunk(ctx context.Context, p rag.Principal, collection, hash string) error {
	_, err := s.rw.ExecContext(ctx, `UPDATE documents SET status = 'failed'
		WHERE tenant_id = ? AND status = 'pending' AND deleted_at IS NULL
		AND collection_id IN (SELECT id FROM collections WHERE tenant_id = ? AND name = ?)
		AND EXISTS (SELECT 1 FROM chunks c WHERE c.document_id = documents.id AND c.chunk_hash = ?)`,
		p.TenantID, p.TenantID, collection, hash)
	return err
}

// RetryDocument puts a failed document back to pending.
func (s *Store) RetryDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) error {
	_, err := s.rw.ExecContext(ctx, `UPDATE documents SET status = 'pending'
		WHERE tenant_id = ? AND path = ? AND status = 'failed' AND deleted_at IS NULL
		AND collection_id IN (SELECT id FROM collections WHERE tenant_id = ? AND name = ?)`,
		p.TenantID, ref.Path, p.TenantID, ref.Collection)
	return err
}

// DocRefs maps the readable ones of the tenant's document ids to collection and path.
func (s *Store) DocRefs(ctx context.Context, p rag.Principal, ids []rag.DocumentID) (map[rag.DocumentID]rag.DocRef, error) {
	js, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	args, err := withACL(p, p.TenantID, string(js))
	if err != nil {
		return nil, err
	}
	rows, err := s.ro.QueryContext(ctx, `SELECT d.id, col.name, d.path FROM documents d
		JOIN collections col ON col.tenant_id = d.tenant_id AND col.id = d.collection_id
		WHERE d.tenant_id = ? AND d.id IN (SELECT value FROM json_each(?)) AND `+readACL(3), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[rag.DocumentID]rag.DocRef{}
	for rows.Next() {
		var id rag.DocumentID
		var ref rag.DocRef
		if err := rows.Scan(&id, &ref.Collection, &ref.Path); err != nil {
			return nil, err
		}
		out[id] = ref
	}
	return out, rows.Err()
}

// PendingCollections lists the collections, of every tenant, with live pending documents.
func (s *Store) PendingCollections(ctx context.Context) ([]store.TenantCollection, error) {
	rows, err := s.ro.QueryContext(ctx, `SELECT DISTINCT col.tenant_id, col.name FROM collections col
		JOIN documents d ON d.tenant_id = col.tenant_id AND d.collection_id = col.id
		WHERE d.status = ? AND d.deleted_at IS NULL ORDER BY col.tenant_id, col.name`, store.StatusPending)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.TenantCollection
	for rows.Next() {
		var c store.TenantCollection
		if err := rows.Scan(&c.TenantID, &c.Name); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListEmbeddings returns the vectors of the chunk hashes in the collection's space.
func (s *Store) ListEmbeddings(ctx context.Context, p rag.Principal, collection string, hashes []string) ([]store.Embedding, error) {
	js, err := json.Marshal(hashes)
	if err != nil {
		return nil, err
	}
	rows, err := s.ro.QueryContext(ctx, `SELECT e.chunk_hash, e.window, e.start_byte, e.end_byte, e.vector FROM embeddings e
		JOIN collections col ON col.tenant_id = e.tenant_id AND col.space_id = e.space_id
		WHERE e.tenant_id = ? AND col.name = ? AND e.chunk_hash IN (SELECT value FROM json_each(?))
		ORDER BY e.chunk_hash, e.window`, p.TenantID, collection, string(js))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.Embedding
	for rows.Next() {
		var e store.Embedding
		var blob []byte
		if err := rows.Scan(&e.ChunkHash, &e.Window, &e.Start, &e.End, &blob); err != nil {
			return nil, err
		}
		e.Vector = decodeVector(blob)
		out = append(out, e)
	}
	return out, rows.Err()
}
