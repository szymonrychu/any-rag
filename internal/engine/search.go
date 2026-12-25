package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/search"
	"github.com/szymonrychu/any-rag/internal/store"
)

const (
	defaultSearchLimit = 10 // when SearchRequest.Limit is 0
	maxSearchLimit     = 100
	maxSearchQueries   = 8
	minSearchPool      = 50 // each ranked list holds max(minSearchPool, 4*limit) candidates
	maxSearchContext   = 3  // clamp of SearchRequest.Context
	defaultPerDocument = 10 // when SearchRequest.MaxPerDocument is 0
)

// Search ranks readable chunks (plan 2.8): a vector list per embedding space
// of the requested collections (the query embedded with that space's
// embedder) and a lexical list, fused by reciprocal rank fusion. Methods pick
// the lists (none: all); graph adds the one-hop neighbours of the top seed
// documents as one more list. Every
// list is read-group filtered inside the store's SQL. The lists are wider than
// the limit; after fusion repeated chunks (same chunk_hash) are dropped and a
// document keeps at most MaxPerDocument hits, and only then is the result cut
// to the limit (at most maxSearchLimit).
//
// When the embedding provider is unavailable, a search with no methods chosen,
// or with lexical among them, goes on without vectors and says so in req.Note.
func (e *Engine) Search(ctx context.Context, p rag.Principal, req rag.SearchRequest) ([]rag.SearchHit, error) {
	hits, err := e.search(ctx, p, req)
	if !errors.Is(err, errEmbedQuery) || ctx.Err() != nil || (len(req.Methods) > 0 && !slices.Contains(req.Methods, rag.SearchLexical)) {
		return hits, err
	}
	cause, unavailable := embed.Unavailable(err)
	if !unavailable {
		return hits, err
	}
	slog.Warn("vector search unavailable, using lexical", "error", err)
	methods := []rag.SearchMethod{rag.SearchLexical}
	if len(req.Methods) == 0 || slices.Contains(req.Methods, rag.SearchGraph) {
		methods = append(methods, rag.SearchGraph)
	}
	req.Methods = methods
	if req.Note != nil {
		*req.Note = rag.LexicalFallbackNote(cause)
	}
	return e.search(ctx, p, req)
}

var errEmbedQuery = errors.New("embed query")

func (e *Engine) search(ctx context.Context, p rag.Principal, req rag.SearchRequest) ([]rag.SearchHit, error) {
	if req.Brief {
		req.Context, req.IncludeContent = 0, false
	}
	var queries []string
	for _, q := range append([]string{req.Query}, req.Queries...) {
		if strings.TrimSpace(q) != "" {
			queries = append(queries, q)
		}
	}
	if len(queries) == 0 {
		return nil, fmt.Errorf("search query is empty: %w", rag.ErrInvalid)
	}
	if len(queries) > maxSearchQueries {
		return nil, fmt.Errorf("too many queries: %d, at most %d allowed: %w", len(queries), maxSearchQueries, rag.ErrInvalid)
	}
	methods, label, err := parseMethods(req.Methods)
	if err != nil {
		return nil, err
	}
	defer func(start time.Time) { e.metrics.Search(label, time.Since(start)) }(time.Now())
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
	// Graph seeds from the requested passes only; from both when neither is.
	seedBoth := methods[rag.SearchGraph] && !methods[rag.SearchVector] && !methods[rag.SearchLexical]
	var vecLists, lexLists [][]rag.ChunkID
	sim, lexical := map[rag.ChunkID]float64{}, map[rag.ChunkID]bool{}
	for _, query := range queries {
		if methods[rag.SearchVector] || seedBoth {
			for space, in := range bySpace {
				hits, err := e.vectorList(ctx, p, space, in, query, pool)
				if err != nil {
					return nil, err
				}
				for _, h := range hits {
					sim[h.ChunkID] = max(sim[h.ChunkID], h.Score)
				}
				vecLists = append(vecLists, chunkIDs(hits, func(h store.VectorHit) rag.ChunkID { return h.ChunkID }))
			}
		}
		if (methods[rag.SearchLexical] || seedBoth) && len(names) > 0 {
			hits, err := e.st.Lexical(ctx, p, store.LexicalQuery{Collections: names, Query: query, K: pool})
			if err != nil {
				return nil, err
			}
			for _, h := range hits {
				lexical[h.ChunkID] = true
			}
			lexLists = append(lexLists, chunkIDs(hits, func(h store.LexicalHit) rag.ChunkID { return h.ChunkID }))
		}
	}
	var lists [][]rag.ChunkID
	graphSet := map[rag.ChunkID]bool{}
	if methods[rag.SearchVector] {
		lists = append(lists, vecLists...)
	}
	if methods[rag.SearchLexical] {
		lists = append(lists, lexLists...)
	}
	if methods[rag.SearchGraph] {
		seedLists := lists
		if len(seedLists) == 0 {
			seedLists = append(slices.Clone(vecLists), lexLists...)
		}
		g, err := e.graphList(ctx, p, search.Fuse(0, seedLists...), limit, names)
		if err != nil {
			return nil, err
		}
		for _, id := range g {
			graphSet[id] = true
		}
		lists = append(lists, g)
	}
	snippetReq := req
	snippetReq.Query = queries[0]
	out, err := e.hits(ctx, p, snippetReq, limit, search.Fuse(0, lists...))
	if err != nil {
		return nil, err
	}
	for i := range out {
		if methods[rag.SearchVector] {
			out[i].Similarity = sim[out[i].Chunk.ID]
		}
		out[i].LexicalMatched = methods[rag.SearchLexical] && lexical[out[i].Chunk.ID]
		out[i].GraphMatched = graphSet[out[i].Chunk.ID]
	}
	if !req.Brief {
		if err := e.attachLinks(ctx, p, out, names); err != nil {
			return nil, err
		}
	}
	if req.IncludeContent {
		seen := map[rag.DocRef]bool{}
		for i := range out {
			ref := rag.DocRef{Collection: out[i].Collection, Path: out[i].Path}
			if seen[ref] {
				continue
			}
			seen[ref] = true
			if out[i].DocumentContent, err = e.st.DocumentContent(ctx, p, ref); err != nil && !isNotFound(err) {
				return nil, err
			}
		}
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
		return nil, fmt.Errorf("%w: %w", errEmbedQuery, err)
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
func (e *Engine) hits(ctx context.Context, p rag.Principal, req rag.SearchRequest, limit int, fused []search.Fused) ([]rag.SearchHit, error) {
	perDoc := cmp.Or(req.MaxPerDocument, defaultPerDocument)
	out := make([]rag.SearchHit, 0, limit)
	docs := make([]rag.DocumentID, 0, limit)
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
		if len(out) == limit {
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
		out = append(out, rag.SearchHit{Chunk: c, Score: f.Score, Snippet: search.Snippet(c.Text, req.Query)})
		docs = append(docs, c.DocumentID)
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
