package engine

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/search"
	"github.com/szymonrychu/any-rag/internal/store"
)

const (
	defaultSearchLimit = 10 // when SearchRequest.Limit is 0
	maxSearchLimit     = 100
	minSearchPool      = 50 // each ranked list holds max(minSearchPool, 4*limit) candidates
	maxSearchContext   = 3  // clamp of SearchRequest.Context
	defaultPerDocument = 3  // when SearchRequest.MaxPerDocument is 0
)

// Search ranks readable chunks (plan 2.8): a vector list per embedding space
// of the requested collections (the query embedded with that space's
// embedder) and a lexical list, fused by reciprocal rank fusion. Mode vector
// or lexical keeps only that side; hybrid (the default) fuses both. Every
// list is read-group filtered inside the store's SQL. The lists are wider than
// the limit; after fusion repeated chunks (same chunk_hash) are dropped and a
// document keeps at most MaxPerDocument hits, and only then is the result cut
// to the limit (at most maxSearchLimit).
func (e *Engine) Search(ctx context.Context, p rag.Principal, req rag.SearchRequest) ([]rag.SearchHit, error) {
	var queries []string
	for _, q := range append([]string{req.Query}, req.Queries...) {
		if strings.TrimSpace(q) != "" {
			queries = append(queries, q)
		}
	}
	if len(queries) == 0 {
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
	limit = min(limit, maxSearchLimit)
	pool := max(minSearchPool, 4*limit)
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
	sim, lexical := map[rag.ChunkID]float64{}, map[rag.ChunkID]bool{}
	for _, query := range queries {
		if mode != rag.SearchLexical {
			for space, in := range bySpace {
				hits, err := e.vectorList(ctx, p, space, in, query, pool)
				if err != nil {
					return nil, err
				}
				for _, h := range hits {
					sim[h.ChunkID] = max(sim[h.ChunkID], h.Score)
				}
				lists = append(lists, chunkIDs(hits, func(h store.VectorHit) rag.ChunkID { return h.ChunkID }))
			}
		}
		if mode != rag.SearchVector && len(names) > 0 {
			hits, err := e.st.Lexical(ctx, p, store.LexicalQuery{Collections: names, Query: query, K: pool})
			if err != nil {
				return nil, err
			}
			for _, h := range hits {
				lexical[h.ChunkID] = true
			}
			lists = append(lists, chunkIDs(hits, func(h store.LexicalHit) rag.ChunkID { return h.ChunkID }))
		}
	}
	out, err := e.hits(ctx, p, req, queries[0], limit, search.Fuse(0, lists...))
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Similarity, out[i].LexicalMatched = sim[out[i].Chunk.ID], lexical[out[i].Chunk.ID]
	}
	return out, nil
}

func (e *Engine) vectorList(ctx context.Context, p rag.Principal, space rag.SpaceID, cols []string, query string, k int) ([]store.VectorHit, error) {
	emb, ok := e.spaces[space]
	if !ok {
		return nil, fmt.Errorf("collections %v: no configured embedder for space %d", cols, space)
	}
	v, err := emb.EmbedQuery(ctx, query)
	if err != nil {
		return nil, err
	}
	return e.st.KNN(ctx, p, store.VectorQuery{Space: space, Collections: cols, Vector: v, K: k})
}

// chunkIDs keeps the ranked chunk ids of a hit list.
func chunkIDs[H any](hits []H, id func(H) rag.ChunkID) []rag.ChunkID {
	ids := make([]rag.ChunkID, len(hits))
	for i, h := range hits {
		ids[i] = id(h)
	}
	return ids
}

// hits loads the fused chunks with their citations, keeping the fused order,
// skipping repeated chunks and documents over their cap, up to limit hits.
func (e *Engine) hits(ctx context.Context, p rag.Principal, req rag.SearchRequest, query string, limit int, fused []search.Fused) ([]rag.SearchHit, error) {
	perDoc := cmp.Or(req.MaxPerDocument, defaultPerDocument)
	keep := limit
	if e.rerank != nil {
		keep = max(limit, e.rerank.TopN)
	}
	out := make([]rag.SearchHit, 0, keep)
	seenHash, perDocCount := map[string]bool{}, map[rag.DocumentID]int{}
	ids := make([]rag.ChunkID, len(fused))
	for i, f := range fused {
		ids[i] = f.ChunkID
	}
	chunks, err := e.st.GetChunks(ctx, p, ids)
	if err != nil {
		return nil, err
	}
	for _, f := range fused {
		if len(out) == keep {
			break
		}
		c, ok := chunks[f.ChunkID]
		if !ok {
			continue // replaced by a newer version since the ranking
		}
		if seenHash[c.ChunkHash] || perDocCount[c.DocumentID] >= perDoc {
			continue
		}
		seenHash[c.ChunkHash] = true
		perDocCount[c.DocumentID]++
		out = append(out, rag.SearchHit{Chunk: c, Score: f.Score, Snippet: search.Snippet(c.Text, query)})
	}
	out = e.rerankHits(ctx, query, out, limit)
	docs := make([]rag.DocumentID, len(out))
	for i, h := range out {
		docs[i] = h.Chunk.DocumentID
	}
	refs, err := e.st.DocRefs(ctx, p, docs)
	if err != nil {
		return nil, err
	}
	for i := range out {
		ref := refs[out[i].Chunk.DocumentID]
		out[i].Collection, out[i].Path = ref.Collection, ref.Path
		if n := min(max(req.Context, 0), maxSearchContext); n > 0 {
			around, err := e.st.ChunksAround(ctx, p, out[i].Chunk.DocumentID, out[i].Chunk.Ordinal, n)
			if err != nil {
				return nil, err
			}
			for _, c := range around {
				out[i].Context = append(out[i].Context, rag.ContextChunk{Ordinal: c.Ordinal, StartLine: c.StartLine, EndLine: c.EndLine, Text: c.Text})
			}
		}
	}
	return out, nil
}

// rerankHits reorders the candidates by reranker score and cuts them to limit.
// Without a reranker, or when it fails (logged, fail open), the fused order is kept.
func (e *Engine) rerankHits(ctx context.Context, query string, hits []rag.SearchHit, limit int) []rag.SearchHit {
	if e.rerank != nil && len(hits) > 1 {
		texts := make([]string, len(hits))
		for i, h := range hits {
			texts[i] = h.Chunk.Text
		}
		scores, err := e.rerank.Scores(ctx, query, texts)
		if err != nil {
			slog.Warn("rerank failed, keeping fused order", "error", err)
		} else {
			for i := range hits {
				hits[i].Score = scores[i]
			}
			slices.SortStableFunc(hits, func(a, b rag.SearchHit) int { return cmp.Compare(b.Score, a.Score) })
		}
	}
	return hits[:min(limit, len(hits))]
}
