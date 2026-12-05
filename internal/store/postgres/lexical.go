package postgres

import (
	"context"
	"fmt"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// lexicalQuery ranks chunks by ts_rank_cd of websearch_to_tsquery ($1 tenant,
// $2 collection names, $3 and $4 the read-group join, $5 text, $6 limit).
// Collections in the default `simple` language use the generated tsv column
// and its GIN index; collections with another fts_language are matched on a
// vector built at query time in that language (no index: only their chunks
// are scanned, and they are the exception).
var lexicalQuery = buildLexicalQuery()

func buildLexicalQuery() string {
	branch := func(vec, lang, cond string) string {
		return fmt.Sprintf(`SELECT c.id, c.document_id, ts_rank_cd(%[1]s, websearch_to_tsquery(%[2]s, $5)) AS score
		FROM chunks c
		JOIN documents d ON d.tenant_id = c.tenant_id AND d.id = c.document_id
		JOIN collections col ON col.tenant_id = d.tenant_id AND col.id = d.collection_id
		WHERE c.tenant_id = $1 AND col.name = ANY($2) AND d.deleted_at IS NULL AND %[3]s
		AND %[1]s @@ websearch_to_tsquery(%[2]s, $5) AND `+readACL(3), vec, lang, cond)
	}
	return `SELECT id, document_id, score FROM (` +
		branch("c.tsv", "'simple'", "col.fts_language = 'simple'") + `
		UNION ALL ` +
		branch("to_tsvector(col.fts_language::regconfig, c.text)", "col.fts_language::regconfig", "col.fts_language <> 'simple'") +
		`) r ORDER BY score DESC, id LIMIT $6`
}

// Lexical ranks chunks with tsvector full-text search.
func (s *Store) Lexical(ctx context.Context, p rag.Principal, q store.LexicalQuery) ([]store.LexicalHit, error) {
	if q.K <= 0 || len(q.Collections) == 0 {
		return nil, nil
	}
	args, err := withACL(p, p.TenantID, q.Collections)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, lexicalQuery, append(args, q.Query, q.K)...)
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

// checkLanguage rejects an fts_language Postgres has no text search
// configuration for, so a typo fails at creation and not at every search.
func checkLanguage(ctx context.Context, q queryer, lang string) error {
	var ok bool
	if err := q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM pg_ts_config WHERE cfgname = $1)", lang).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("fts_language %q: no such text search configuration", lang)
	}
	return nil
}
