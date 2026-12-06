package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// Lexical tsqueries in each collection's fts_language: all words
// (websearch_to_tsquery) and any word (the plain query's ANDs turned to ORs).
const (
	andTsquery = "websearch_to_tsquery(col.fts_language::regconfig, $5)"
	orTsquery  = "replace(plainto_tsquery(col.fts_language::regconfig, $5)::text, '&', '|')::tsquery"
)

// lexicalQuery ranks chunks by ts_rank_cd of tsq over chunks.tsv (written by
// a trigger in the collection's language, walked through its GIN index) with
// normalisation 1, so long chunks do not win by length ($1 tenant,
// $2 collection names, $3 and $4 the read-group join, $5 text, $6 limit).
func lexicalQuery(tsq string) string {
	return fmt.Sprintf(`SELECT c.id, c.document_id, ts_rank_cd(c.tsv, %[1]s, 1) AS score
		FROM chunks c
		JOIN documents d ON d.tenant_id = c.tenant_id AND d.id = c.document_id
		JOIN collections col ON col.tenant_id = d.tenant_id AND col.id = d.collection_id
		WHERE c.tenant_id = $1 AND col.name = ANY($2) AND d.deleted_at IS NULL
		AND c.tsv @@ %[1]s AND `+readACL(3)+`
		ORDER BY score DESC, c.id LIMIT $6`, tsq)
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
	args = append(args, q.Query, q.K)
	return store.AndThenOr(q.K, func(anyWord bool) (*sql.Rows, error) {
		tsq := andTsquery
		if anyWord {
			tsq = orTsquery
		}
		return s.db.QueryContext(ctx, lexicalQuery(tsq), args...)
	})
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
