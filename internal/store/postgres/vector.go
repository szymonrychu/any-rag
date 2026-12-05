package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/pgvector/pgvector-go"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// maxHNSWDims is pgvector's largest indexable halfvec; wider spaces are
// searched by an exact scan.
const maxHNSWDims = 4000

// ensureIndex creates the space's partial HNSW index on the untyped halfvec
// column (cast to the space's dimensions, cosine distance). The advisory lock
// serialises the DDL between replicas registering spaces at once; an existing
// index is detected first because CREATE INDEX locks the table even when it
// then skips.
func ensureIndex(ctx context.Context, tx *sql.Tx, space rag.SpaceID, dims int) error {
	if dims > maxHNSWDims {
		return nil
	}
	name := fmt.Sprintf("embeddings_hnsw_%d", space)
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext('any-rag embeddings hnsw'))"); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT to_regclass($1) IS NOT NULL", name).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.ExecContext(ctx, fmt.Sprintf(
		"CREATE INDEX %s ON embeddings USING hnsw ((vector::halfvec(%d)) halfvec_cosine_ops) WHERE space_id = %d", name, dims, space))
	return err
}

func spaceDims(ctx context.Context, q queryer, space rag.SpaceID) (int, error) {
	var dims int
	err := q.QueryRowContext(ctx, "SELECT dims FROM embedding_spaces WHERE id = $1", space).Scan(&dims)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("space %d: %w", space, store.ErrNotFound)
	}
	return dims, err
}

// PutEmbeddings stores new vectors as halfvec and marks ready the documents
// whose chunk hashes are all embedded.
func (s *Store) PutEmbeddings(ctx context.Context, p rag.Principal, space rag.SpaceID, es []store.Embedding) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		dims, err := spaceDims(ctx, tx, space)
		if err != nil {
			return err
		}
		for _, e := range es {
			if err := store.CheckDims(space, dims, e.Vector); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO embeddings (tenant_id, space_id, chunk_hash, "window", vector)
				VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`, p.TenantID, space, e.ChunkHash, e.Window, pgvector.NewHalfVector(e.Vector)); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE documents SET status = 'ready'
			WHERE tenant_id = $1 AND status = 'pending' AND deleted_at IS NULL
			AND collection_id IN (SELECT id FROM collections WHERE tenant_id = $1 AND space_id = $2)
			AND NOT EXISTS (SELECT 1 FROM chunks c WHERE c.tenant_id = $1 AND c.document_id = documents.id
				AND NOT EXISTS (SELECT 1 FROM embeddings e WHERE e.tenant_id = $1 AND e.space_id = $2 AND e.chunk_hash = c.chunk_hash))`,
			p.TenantID, space)
		return err
	})
}

// KNN scans the space's HNSW index with the read-group filter in the WHERE
// clause; iterative scans keep the index walking until enough readable windows
// are found, and the window limit grows until they cover K chunks.
func (s *Store) KNN(ctx context.Context, p rag.Principal, q store.VectorQuery) ([]store.VectorHit, error) {
	dims, err := spaceDims(ctx, s.db, q.Space)
	if err != nil {
		return nil, err
	}
	if err := store.CheckDims(q.Space, dims, q.Vector); err != nil {
		return nil, err
	}
	if q.K <= 0 || len(q.Collections) == 0 {
		return nil, nil
	}
	// The space id and dimensions are integers from the database, inlined so
	// the planner can match the partial index predicate and expression.
	query := fmt.Sprintf(`WITH visible AS (
		SELECT c.id, c.document_id, c.chunk_hash FROM chunks c
		JOIN documents d ON d.tenant_id = c.tenant_id AND d.id = c.document_id
		JOIN collections col ON col.tenant_id = d.tenant_id AND col.id = d.collection_id
		WHERE c.tenant_id = $1 AND col.space_id = %[1]d AND col.name = ANY($2)
		AND d.status = 'ready' AND d.deleted_at IS NULL
		AND ($3 OR EXISTS (SELECT 1 FROM document_groups g WHERE g.tenant_id = d.tenant_id AND g.document_id = d.id
			AND g.mode = 'read' AND g.group_name IN (SELECT jsonb_array_elements_text($4::jsonb))))),
	knn AS MATERIALIZED (
		SELECT e.chunk_hash, e."window", (e.vector::halfvec(%[2]d)) <=> $5::halfvec(%[2]d) AS distance FROM embeddings e
		WHERE e.space_id = %[1]d AND e.tenant_id = $1 AND e.chunk_hash IN (SELECT chunk_hash FROM visible)
		ORDER BY distance LIMIT $6)
	SELECT knn.chunk_hash, knn."window", v.id, v.document_id, knn.distance FROM knn JOIN visible v ON v.chunk_hash = knn.chunk_hash`,
		q.Space, dims)
	groups, err := json.Marshal(append([]string{}, p.Groups...))
	if err != nil {
		return nil, err
	}
	args := []any{p.TenantID, q.Collections, p.BypassACL(), string(groups), pgvector.NewHalfVector(q.Vector)}
	var hits []store.VectorHit
	err = s.readTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "SET LOCAL hnsw.iterative_scan = relaxed_order"); err != nil {
			return err
		}
		var err error
		hits, _, err = store.NearestChunks(q.K, 0, func(limit int) ([]store.WindowMatch, error) {
			return windowMatches(ctx, tx, query, append(args, limit)...)
		})
		return err
	})
	return hits, err
}

func windowMatches(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]store.WindowMatch, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.WindowMatch
	for rows.Next() {
		var m store.WindowMatch
		if err := rows.Scan(&m.ChunkHash, &m.Window, &m.ChunkID, &m.DocumentID, &m.Distance); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
