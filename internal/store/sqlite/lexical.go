package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// ftsQuery turns free text into an FTS5 query that cannot be a syntax error:
// every whitespace-separated word becomes a quoted string, joined by sep (" "
// is an implicit AND, " OR " any word). An empty result means nothing to search.
func ftsQuery(text, sep string) string {
	words := strings.Fields(text)
	for i, w := range words {
		words[i] = `"` + strings.ReplaceAll(w, `"`, `""`) + `"`
	}
	return strings.Join(words, sep)
}

// Lexical ranks chunks by FTS5 bm25, a heading path or document path match
// weighing 4 times a text match. The tokenizer is the language-agnostic
// unicode61, so a collection's fts_language does not change SQLite matching.
func (s *Store) Lexical(ctx context.Context, p rag.Principal, q store.LexicalQuery) ([]store.LexicalHit, error) {
	if q.K <= 0 || strings.TrimSpace(q.Query) == "" || len(q.Collections) == 0 {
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
	return store.AndThenOr(q.K, func(anyWord bool) (*sql.Rows, error) {
		sep := " "
		if anyWord {
			sep = " OR "
		}
		return s.ro.QueryContext(ctx, `SELECT c.id, c.document_id, -bm25(chunks_fts, 1, 4, 4) AS score FROM chunks_fts
		JOIN chunks c ON c.seq = chunks_fts.rowid
		JOIN documents d ON d.tenant_id = c.tenant_id AND d.id = c.document_id
		JOIN collections col ON col.tenant_id = d.tenant_id AND col.id = d.collection_id
		WHERE chunks_fts MATCH ?1 AND c.tenant_id = ?2 AND col.name IN (SELECT value FROM json_each(?3))
		AND d.deleted_at IS NULL
		AND `+readACL(4)+`
		ORDER BY score DESC, c.id LIMIT ?6`, ftsQuery(q.Query, sep), p.TenantID, string(cols), p.BypassACL(), groups, q.K)
	})
}
