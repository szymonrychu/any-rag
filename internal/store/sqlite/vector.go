package sqlite

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
	_ "modernc.org/sqlite/vec" // registers sqlite-vec (vec0) on every connection
)

// vec0MaxK is sqlite-vec's largest k for one KNN query.
const vec0MaxK = 4096

// vecTable names the vec0 table of a space; its rowids are embeddings.id.
func vecTable(space rag.SpaceID) string { return fmt.Sprintf("vec_space_%d", space) }

// ensureVecTable creates the space's vec0 table (exhaustive cosine KNN) and
// backfills the embeddings it lacks (those stored before migration 00003).
func ensureVecTable(ctx context.Context, tx *sql.Tx, space rag.SpaceID, dims int) error {
	t := vecTable(space)
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(
		"CREATE VIRTUAL TABLE IF NOT EXISTS %s USING vec0(embedding float[%d] distance_metric=cosine)", t, dims)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %[1]s (rowid, embedding)
		SELECT id, vector FROM embeddings WHERE space_id = ? AND id NOT IN (SELECT rowid FROM %[1]s)`, t), space)
	return err
}

func spaceDims(ctx context.Context, q queryer, space rag.SpaceID) (int, error) {
	var dims int
	err := q.QueryRowContext(ctx, "SELECT dims FROM embedding_spaces WHERE id = ?", space).Scan(&dims)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("space %d: %w", space, rag.ErrNotFound)
	}
	return dims, err
}

func encodeVector(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return b
}

func decodeVector(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}

// PutEmbeddings stores new vectors in the embeddings table and the space's
// vec0 table (both are kept in every mode, so the mode can change), then marks
// ready the documents whose chunk hashes are all embedded.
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
			blob := encodeVector(e.Vector)
			var id int64
			err := tx.QueryRowContext(ctx, `INSERT INTO embeddings (tenant_id, space_id, chunk_hash, window, vector, start_byte, end_byte)
				VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING RETURNING id`,
				p.TenantID, space, e.ChunkHash, e.Window, blob, e.Start, e.End).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO "+vecTable(space)+" (rowid, embedding) VALUES (?, ?)", id, blob); err != nil {
				return err
			}
		}
		// A batch only completes documents owning one of its hashes; an empty
		// batch sweeps every pending document of the space.
		scope, args := "", []any{p.TenantID, space}
		if len(es) > 0 {
			hashes := make([]string, len(es))
			for i, e := range es {
				hashes[i] = e.ChunkHash
			}
			js, err := json.Marshal(hashes)
			if err != nil {
				return err
			}
			scope = " AND EXISTS (SELECT 1 FROM chunks h WHERE h.tenant_id = ?1 AND h.document_id = documents.id AND h.chunk_hash IN (SELECT value FROM json_each(?3)))"
			args = append(args, string(js))
		}
		_, err = tx.ExecContext(ctx, `UPDATE documents SET status = 'ready'
			WHERE tenant_id = ?1 AND status = 'pending' AND deleted_at IS NULL`+scope+`
			AND collection_id IN (SELECT id FROM collections WHERE tenant_id = ?1 AND space_id = ?2)
			AND NOT EXISTS (SELECT 1 FROM chunks c WHERE c.tenant_id = ?1 AND c.document_id = documents.id
				AND NOT EXISTS (SELECT 1 FROM embeddings e WHERE e.tenant_id = ?1 AND e.space_id = ?2 AND e.chunk_hash = c.chunk_hash))`, args...)
		return err
	})
}

// visibleChunks selects the chunks of ready, live documents in the queried
// collections that the principal may read (?1 tenant, ?2 space, ?3 collection
// names and ?5 groups as JSON arrays, ?4 admin).
func visibleChunks() string {
	return `WITH visible AS (
	SELECT c.id, c.document_id, c.chunk_hash FROM chunks c
	JOIN documents d ON d.tenant_id = c.tenant_id AND d.id = c.document_id
	JOIN collections col ON col.tenant_id = d.tenant_id AND col.id = d.collection_id
	WHERE c.tenant_id = ?1 AND col.space_id = ?2 AND col.name IN (SELECT value FROM json_each(?3))
	AND d.status = 'ready' AND d.deleted_at IS NULL
	AND ` + readACL(4) + `)`
}

// KNN answers from the vec0 table, falling back to the brute-force scan when
// the readable windows exceed vec0's k limit; with BruteForce it always scans.
func (s *Store) KNN(ctx context.Context, p rag.Principal, q store.VectorQuery) ([]store.VectorHit, error) {
	dims, err := spaceDims(ctx, s.ro, q.Space)
	if err != nil {
		return nil, err
	}
	if err := store.CheckDims(q.Space, dims, q.Vector); err != nil {
		return nil, err
	}
	if q.K <= 0 || len(q.Collections) == 0 {
		return nil, nil
	}
	cols, err := json.Marshal(q.Collections)
	if err != nil {
		return nil, err
	}
	groups, err := store.GroupsJSON(p)
	if err != nil {
		return nil, err
	}
	args := []any{p.TenantID, q.Space, string(cols), p.BypassACL(), groups, encodeVector(q.Vector)}
	if !s.bruteForce {
		hits, ok, err := store.NearestChunks(q.K, vec0MaxK, func(limit int) ([]store.WindowMatch, error) {
			return s.windowMatches(ctx, visibleChunks()+`,
				win AS (SELECT e.id, e.chunk_hash, e.window, e.start_byte, e.end_byte FROM embeddings e
					WHERE e.tenant_id = ?1 AND e.space_id = ?2 AND e.chunk_hash IN (SELECT chunk_hash FROM visible)),
				knn AS MATERIALIZED (SELECT rowid, distance FROM `+vecTable(q.Space)+`
					WHERE embedding MATCH ?6 AND k = ?7 AND rowid IN (SELECT id FROM win))
				SELECT win.chunk_hash, win.window, win.start_byte, win.end_byte, v.id, v.document_id, knn.distance
				FROM knn JOIN win ON win.id = knn.rowid JOIN visible v ON v.chunk_hash = win.chunk_hash`,
				nil, append(args, limit)...)
		})
		if err != nil || ok {
			return hits, err
		}
	}
	ms, err := s.windowMatches(ctx, visibleChunks()+`
		SELECT e.chunk_hash, e.window, e.start_byte, e.end_byte, v.id, v.document_id, e.vector FROM embeddings e
		JOIN visible v ON v.chunk_hash = e.chunk_hash WHERE e.tenant_id = ?1 AND e.space_id = ?2`,
		q.Vector, args[:5]...)
	return store.TopChunks(ms, q.K), err
}

// windowMatches runs a window query. With query set, the last column is the
// stored vector and the distance is computed here (brute force); otherwise it
// is the distance itself.
func (s *Store) windowMatches(ctx context.Context, sqlText string, query []float32, args ...any) ([]store.WindowMatch, error) {
	rows, err := s.ro.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.WindowMatch
	for rows.Next() {
		var m store.WindowMatch
		var last any
		if err := rows.Scan(&m.ChunkHash, &m.Window, &m.Start, &m.End, &m.ChunkID, &m.DocumentID, &last); err != nil {
			return nil, err
		}
		switch v := last.(type) {
		case []byte:
			m.Distance = cosineDistance(query, decodeVector(v))
		case float64:
			m.Distance = v
		default:
			return nil, fmt.Errorf("window match: unexpected %T", last)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func cosineDistance(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 1
	}
	return 1 - dot/math.Sqrt(na*nb)
}
