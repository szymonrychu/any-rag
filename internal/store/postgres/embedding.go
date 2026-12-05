package postgres

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// SetCollectionSpace rebinds the collection and marks its live documents pending.
func (s *Store) SetCollectionSpace(ctx context.Context, p rag.Principal, name string, space rag.SpaceID) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		id, err := collectionID(ctx, tx, p, name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE collections SET space_id = $1 WHERE tenant_id = $2 AND id = $3", space, p.TenantID, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE documents SET status = $1 WHERE tenant_id = $2 AND collection_id = $3 AND deleted_at IS NULL",
			statusPending, p.TenantID, id)
		return err
	})
}

// MissingEmbeddings lists chunk hashes of the collection without an embedding in its space.
func (s *Store) MissingEmbeddings(ctx context.Context, p rag.Principal, collection string, limit int) ([]rag.Chunk, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.chunk_hash, MIN(c.heading_path), MIN(c.text) FROM chunks c
		JOIN documents d ON d.tenant_id = c.tenant_id AND d.id = c.document_id
		JOIN collections col ON col.tenant_id = d.tenant_id AND col.id = d.collection_id
		WHERE c.tenant_id = $1 AND col.name = $2 AND d.deleted_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM embeddings e WHERE e.tenant_id = c.tenant_id AND e.space_id = col.space_id AND e.chunk_hash = c.chunk_hash)
		GROUP BY c.chunk_hash ORDER BY c.chunk_hash LIMIT $3`, p.TenantID, collection, limit)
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

// DocRefs maps the tenant's document ids to collection and path.
func (s *Store) DocRefs(ctx context.Context, p rag.Principal, ids []rag.DocumentID) (map[rag.DocumentID]rag.DocRef, error) {
	js, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT d.id, col.name, d.path FROM documents d
		JOIN collections col ON col.tenant_id = d.tenant_id AND col.id = d.collection_id
		WHERE d.tenant_id = $1 AND d.id IN (SELECT jsonb_array_elements_text($2::jsonb))`, p.TenantID, string(js))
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
