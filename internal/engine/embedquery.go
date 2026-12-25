package engine

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/markdown"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// embedQuery embeds the query, or as much of its start as the embedder takes:
// the first window at its limit, halved while it is refused for its length.
// used is the bytes of query the vector stands for, len(query) when all of it.
func (e *Engine) embedQuery(ctx context.Context, emb embed.Embedder, query string) (v []float32, used int, err error) {
	limit := windowLimit(emb, emb.Space().QueryPrefix)
	whole := len(strings.TrimRightFunc(query, unicode.IsSpace))
	for {
		w := markdown.Chunk{Text: query}.Windows(limit, 0)[0]
		v, err = emb.EmbedQuery(ctx, w.Text)
		switch {
		case err == nil && w.End >= whole:
			return v, len(query), nil
		case err == nil:
			return v, w.End, nil
		case !embed.TooLong(err):
			return nil, 0, fmt.Errorf("%w: %w", errEmbedQuery, err)
		}
		limit = markdown.EstimateTokens(w.Text) / 2
		if limit < minWindowTokens {
			return nil, 0, rag.Refused(rag.ErrInvalid, "the query is too long for the embedder: shorten it")
		}
	}
}
