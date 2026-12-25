package postgres

import (
	"context"
	"database/sql"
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
		return 0, fmt.Errorf("space %d: %w", space, rag.ErrNotFound)
	}
	return dims, err
}

// finalizeQuery marks ready the pending documents of tenant $1 in the
// collections of space $2 whose chunks are all embedded; scoped adds the
// batch filter on the hashes $3. Document ids are globally unique (the primary
// key of documents), so the chunks probe filters by document id alone and the
// planner walks chunks (document_id, ordinal) even when the tenant is absent
// from the statistics (a tenant filter there made it scan every tenant chunk
// per candidate document). The embeddings probe carries the full primary key
// (tenant_id, space_id, chunk_hash).
func finalizeQuery(scoped bool) string {
	scope := ""
	if scoped {
		scope = " AND EXISTS (SELECT 1 FROM chunks h WHERE h.tenant_id = $1 AND h.document_id = documents.id AND h.chunk_hash = ANY($3))"
	}
	return `UPDATE documents SET status = 'ready'
		WHERE tenant_id = $1 AND status = 'pending' AND deleted_at IS NULL` + scope + `
		AND collection_id IN (SELECT id FROM collections WHERE tenant_id = $1 AND space_id = $2)
		AND NOT EXISTS (SELECT 1 FROM chunks c WHERE c.document_id = documents.id
			AND NOT EXISTS (SELECT 1 FROM embeddings e WHERE e.tenant_id = $1 AND e.space_id = $2 AND e.chunk_hash = c.chunk_hash))`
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
			if _, err := tx.ExecContext(ctx, `INSERT INTO embeddings (tenant_id, space_id, chunk_hash, "window", vector, start_byte, end_byte)
				VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT DO NOTHING`,
				p.TenantID, space, e.ChunkHash, e.Window, pgvector.NewHalfVector(e.Vector), e.Start, e.End); err != nil {
				return err
			}
		}
		// A batch only completes documents owning one of its hashes; an empty
		// batch sweeps every pending document of the space.
		args := []any{p.TenantID, space}
		if len(es) > 0 {
			hashes := make([]string, len(es))
			for i, e := range es {
				hashes[i] = e.ChunkHash
			}
			args = append(args, hashes)
		}
		_, err = tx.ExecContext(ctx, finalizeQuery(len(es) > 0), args...)
		return err
	})
}

// visibleChunks is the FROM and WHERE of the chunks c (of documents d) in the
// queried collections the principal may read ($1 tenant, $2 collection names,
// $3 and $4 the read-group join); %[1]d is the space id.
const visibleChunks = `chunks c
	JOIN documents d ON d.tenant_id = c.tenant_id AND d.id = c.document_id
	JOIN collections col ON col.tenant_id = d.tenant_id AND col.id = d.collection_id
	WHERE c.tenant_id = $1 AND col.space_id = %[1]d AND col.name = ANY($2)
	AND d.status = 'ready' AND d.deleted_at IS NULL AND `

// knnIndexQuery returns the $6 nearest readable windows of the space. The
// ORDER BY distance LIMIT runs on embeddings alone, filtered by the partial
// index predicate (space id inlined) and the index expression (dimensions
// inlined), so the planner walks embeddings_hnsw_<space>; readability is a
// correlated EXISTS, planned as a nested-loop semijoin probing chunks_hash per
// index candidate, which keeps the index order. The windows are then joined to
// their readable chunks.
func knnIndexQuery(space rag.SpaceID, dims int) string {
	return fmt.Sprintf(`WITH knn AS MATERIALIZED (
		SELECT e.chunk_hash, e."window", e.start_byte, e.end_byte, (e.vector::halfvec(%[2]d)) <=> $5::halfvec(%[2]d) AS distance FROM embeddings e
		WHERE e.space_id = %[1]d AND e.tenant_id = $1
		AND EXISTS (SELECT 1 FROM `+visibleChunks+readACL(3)+` AND c.chunk_hash = e.chunk_hash)
		ORDER BY distance LIMIT $6)
	SELECT e.chunk_hash, e."window", e.start_byte, e.end_byte, c.id, c.document_id, e.distance FROM knn e, `+visibleChunks+readACL(3)+`
	AND c.chunk_hash = e.chunk_hash`, space, dims)
}

// knnExactQuery returns every readable window of the space with its distance;
// without ORDER BY it cannot use the index, so nothing is missed. It is the
// rare path, reached only when the index scan yields fewer than K chunks (the
// principal can read fewer than K chunks, or the scan hit hnsw.max_scan_tuples),
// and it reads every readable window of the space: no cap, because a cap could
// drop a nearest window and break the "never fewer hits than readable" promise.
func knnExactQuery(space rag.SpaceID, dims int) string {
	return fmt.Sprintf(`SELECT e.chunk_hash, e."window", e.start_byte, e.end_byte, c.id, c.document_id,
		(e.vector::halfvec(%[2]d)) <=> $5::halfvec(%[2]d) FROM embeddings e, `+visibleChunks+readACL(3)+`
	AND e.space_id = %[1]d AND e.tenant_id = $1 AND c.chunk_hash = e.chunk_hash`, space, dims)
}

// KNN walks the space's HNSW index with an iterative scan, which keeps
// visiting candidates until LIMIT readable windows pass the ACL filter; the
// limit grows until the windows cover K chunks. A scan that stops short of
// the limit with fewer than K chunks (the readable set is small, or the scan
// hit hnsw.max_scan_tuples) is answered by the exact scan, so a query never
// returns fewer hits than the principal can read.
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
	args, err := withACL(p, p.TenantID, q.Collections)
	if err != nil {
		return nil, err
	}
	args = append(args, pgvector.NewHalfVector(q.Vector))
	var hits []store.VectorHit
	err = s.readTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "SET LOCAL hnsw.iterative_scan = relaxed_order"); err != nil {
			return err
		}
		var err error
		hits, _, err = store.NearestChunks(q.K, 0, func(limit int) ([]store.WindowMatch, error) {
			// ef_search at least the limit (pgvector's maximum is 1000) keeps recall up.
			if _, err := tx.ExecContext(ctx, "SELECT set_config('hnsw.ef_search', $1, true)", fmt.Sprint(min(max(limit, 40), 1000))); err != nil {
				return nil, err
			}
			return windowMatches(ctx, tx, knnIndexQuery(q.Space, dims), append(args, limit)...)
		})
		if err != nil || len(hits) == q.K {
			return err
		}
		ms, err := windowMatches(ctx, tx, knnExactQuery(q.Space, dims), args...)
		hits = store.TopChunks(ms, q.K)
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
		if err := rows.Scan(&m.ChunkHash, &m.Window, &m.Start, &m.End, &m.ChunkID, &m.DocumentID, &m.Distance); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
