package sqlite

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// ftsQuery turns free text into an FTS5 query that cannot be a syntax error:
// every whitespace-separated word becomes a quoted string (an implicit AND,
// like websearch_to_tsquery). An empty result means nothing to search.
func ftsQuery(text string) string {
	words := strings.Fields(text)
	for i, w := range words {
		words[i] = `"` + strings.ReplaceAll(w, `"`, `""`) + `"`
	}
	return strings.Join(words, " ")
}

// Lexical ranks chunks by FTS5 bm25. The tokenizer is the language-agnostic
// unicode61, so a collection's fts_language does not change SQLite matching.
func (s *Store) Lexical(ctx context.Context, p rag.Principal, q store.LexicalQuery) ([]store.LexicalHit, error) {
	match := ftsQuery(q.Query)
	if q.K <= 0 || match == "" || len(q.Collections) == 0 {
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
	rows, err := s.ro.QueryContext(ctx, `SELECT c.id, c.document_id, -bm25(chunks_fts) AS score FROM chunks_fts
		JOIN chunks c ON c.seq = chunks_fts.rowid
		JOIN documents d ON d.tenant_id = c.tenant_id AND d.id = c.document_id
		JOIN collections col ON col.tenant_id = d.tenant_id AND col.id = d.collection_id
		WHERE chunks_fts MATCH ?1 AND c.tenant_id = ?2 AND col.name IN (SELECT value FROM json_each(?3))
		AND d.deleted_at IS NULL
		AND (?4 OR EXISTS (SELECT 1 FROM document_groups g WHERE g.tenant_id = d.tenant_id AND g.document_id = d.id
			AND g.mode = 'read' AND g.group_name IN (SELECT value FROM json_each(?5))))
		ORDER BY score DESC, c.id LIMIT ?6`, match, p.TenantID, string(cols), p.BypassACL(), groups, q.K)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.LexicalHit
	for rows.Next() {
		var h store.LexicalHit
		if err := rows.Scan(&h.ChunkID, &h.DocumentID, &h.Score); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
