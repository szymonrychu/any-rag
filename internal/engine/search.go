package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/search"
	"github.com/szymonrychu/any-rag/internal/store"
)

// defaultSearchLimit applies when SearchRequest.Limit is 0.
const defaultSearchLimit = 10

// Search ranks readable chunks (plan 2.8): a vector list per embedding space
// of the requested collections (the query embedded with that space's
// embedder) and a lexical list, fused by reciprocal rank fusion. Mode vector
// or lexical keeps only that side; hybrid (the default) fuses both. Every
// list is read-group filtered inside the store's SQL.
func (e *Engine) Search(ctx context.Context, p rag.Principal, req rag.SearchRequest) ([]rag.SearchHit, error) {
	if strings.TrimSpace(req.Query) == "" {
		return nil, fmt.Errorf("search query is empty: %w", rag.ErrInvalid)
	}
	mode := req.Mode
	if mode == "" {
		mode = rag.SearchHybrid
	}
	if !mode.Valid() {
		return nil, fmt.Errorf("search mode %q: want hybrid, vector or lexical", mode)
	}
	defer func(start time.Time) { e.metrics.Search(string(mode), time.Since(start)) }(time.Now())
	limit := req.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	cols, err := e.st.ListCollections(ctx, p)
	if err != nil {
		return nil, err
	}
	bySpace := map[rag.SpaceID][]string{}
	var names []string
	for _, c := range cols {
		if len(req.Collections) == 0 || slices.Contains(req.Collections, c.Name) {
			bySpace[c.SpaceID] = append(bySpace[c.SpaceID], c.Name)
			names = append(names, c.Name)
		}
	}
	for _, want := range req.Collections {
		if !slices.Contains(names, want) {
			return nil, fmt.Errorf("search collection %q: %w", want, rag.ErrNotFound)
		}
	}
	var lists [][]rag.ChunkID
	if mode != rag.SearchLexical {
		for space, in := range bySpace {
			ids, err := e.vectorList(ctx, p, space, in, req.Query, limit)
			if err != nil {
				return nil, err
			}
			lists = append(lists, ids)
		}
	}
	if mode != rag.SearchVector && len(names) > 0 {
		hits, err := e.st.Lexical(ctx, p, store.LexicalQuery{Collections: names, Query: req.Query, K: limit})
		if err != nil {
			return nil, err
		}
		lists = append(lists, chunkIDs(hits, func(h store.LexicalHit) rag.ChunkID { return h.ChunkID }))
	}
	return e.hits(ctx, p, req.Query, search.Fuse(limit, lists...))
}

func (e *Engine) vectorList(ctx context.Context, p rag.Principal, space rag.SpaceID, cols []string, query string, k int) ([]rag.ChunkID, error) {
	emb, ok := e.spaces[space]
	if !ok {
		return nil, fmt.Errorf("collections %v: no configured embedder for space %d", cols, space)
	}
	v, err := emb.EmbedQuery(ctx, query)
	if err != nil {
		return nil, err
	}
	hits, err := e.st.KNN(ctx, p, store.VectorQuery{Space: space, Collections: cols, Vector: v, K: k})
	if err != nil {
		return nil, err
	}
	return chunkIDs(hits, func(h store.VectorHit) rag.ChunkID { return h.ChunkID }), nil
}

// chunkIDs keeps the ranked chunk ids of a hit list.
func chunkIDs[H any](hits []H, id func(H) rag.ChunkID) []rag.ChunkID {
	ids := make([]rag.ChunkID, len(hits))
	for i, h := range hits {
		ids[i] = id(h)
	}
	return ids
}

// hits loads the fused chunks with their citations, keeping the fused order.
func (e *Engine) hits(ctx context.Context, p rag.Principal, query string, fused []search.Fused) ([]rag.SearchHit, error) {
	out := make([]rag.SearchHit, 0, len(fused))
	docs := make([]rag.DocumentID, 0, len(fused))
	for _, f := range fused {
		c, err := e.st.GetChunk(ctx, p, f.ChunkID)
		if isNotFound(err) {
			continue // replaced by a newer version since the ranking
		}
		if err != nil {
			return nil, err
		}
		out = append(out, rag.SearchHit{Chunk: c, Score: f.Score, Snippet: search.Snippet(c.Text, query)})
		docs = append(docs, c.DocumentID)
	}
	refs, err := e.st.DocRefs(ctx, p, docs)
	if err != nil {
		return nil, err
	}
	for i := range out {
		ref := refs[out[i].Chunk.DocumentID]
		out[i].Collection, out[i].Path = ref.Collection, ref.Path
	}
	return out, nil
}
