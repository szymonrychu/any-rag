package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/search"
	"github.com/szymonrychu/any-rag/internal/store"
)

// methodSet is the requested search methods (all when none were given).
type methodSet map[rag.SearchMethod]bool

func parseMethods(ms []rag.SearchMethod) (methodSet, string, error) {
	if len(ms) == 0 {
		ms = []rag.SearchMethod{rag.SearchVector, rag.SearchLexical, rag.SearchGraph}
	}
	set := methodSet{}
	for _, m := range ms {
		if !m.Valid() {
			return nil, "", fmt.Errorf("search method %q: want vector, lexical or graph: %w", m, rag.ErrInvalid)
		}
		set[m] = true
	}
	names := make([]string, 0, len(set))
	for m := range set {
		names = append(names, string(m))
	}
	slices.Sort(names)
	return set, strings.Join(names, "+"), nil
}

// graphList is the neighbour list: one hop over the links of the documents of
// the top limit seed chunks, within names. A neighbour ranks as its best seed
// and stands for its best chunk already in the seed lists, else ordinal 0.
func (e *Engine) graphList(ctx context.Context, p rag.Principal, seeds []search.Fused, limit int, names []string) ([]rag.ChunkID, error) {
	ids := make([]rag.ChunkID, len(seeds))
	for i, f := range seeds {
		ids[i] = f.ChunkID
	}
	chunks, err := e.st.GetChunks(ctx, p, ids)
	if err != nil {
		return nil, err
	}
	rank, best := map[rag.DocumentID]int{}, map[rag.DocumentID]rag.ChunkID{}
	var seedDocs []rag.DocumentID
	for i, id := range ids {
		c, ok := chunks[id]
		if !ok {
			continue
		}
		if _, ok := best[c.DocumentID]; !ok {
			best[c.DocumentID] = id
		}
		if _, ok := rank[c.DocumentID]; !ok && i < limit {
			rank[c.DocumentID] = i
			seedDocs = append(seedDocs, c.DocumentID)
		}
	}
	edges, err := e.st.Edges(ctx, p, seedDocs)
	if err != nil {
		return nil, err
	}
	type neighbour struct {
		id   rag.DocumentID
		ref  rag.DocRef
		rank int
	}
	var ns []neighbour
	seen := map[rag.DocumentID]int{}
	for _, ed := range edges {
		if !slices.Contains(names, ed.From.Collection) || !slices.Contains(names, ed.To.Collection) {
			continue
		}
		for _, side := range []struct {
			seed, other rag.DocumentID
			ref         rag.DocRef
		}{{ed.FromID, ed.ToID, ed.To}, {ed.ToID, ed.FromID, ed.From}} {
			r, ok := rank[side.seed]
			if !ok {
				continue
			}
			if i, dup := seen[side.other]; dup {
				ns[i].rank = min(ns[i].rank, r)
				continue
			}
			seen[side.other] = len(ns)
			ns = append(ns, neighbour{side.other, side.ref, r})
		}
	}
	slices.SortStableFunc(ns, func(a, b neighbour) int { return a.rank - b.rank })
	out := make([]rag.ChunkID, 0, len(ns))
	for _, n := range ns {
		if id, ok := best[n.id]; ok {
			out = append(out, id)
			continue
		}
		first, err := e.st.ListChunks(ctx, p, n.ref)
		if err != nil {
			return nil, err
		}
		if len(first) > 0 {
			out = append(out, first[0].ID)
		}
	}
	return out, nil
}

// attachLinks sets each hit's Links to the readable links of its document
// whose both ends are in names, like the graph list.
func (e *Engine) attachLinks(ctx context.Context, p rag.Principal, out []rag.SearchHit, names []string) error {
	docs := make([]rag.DocumentID, len(out))
	for i, h := range out {
		docs[i] = h.Chunk.DocumentID
	}
	edges, err := e.st.Edges(ctx, p, docs)
	if err != nil {
		return err
	}
	byDoc := map[rag.DocumentID][]store.Edge{}
	for _, ed := range edges {
		if !slices.Contains(names, ed.From.Collection) || !slices.Contains(names, ed.To.Collection) {
			continue
		}
		byDoc[ed.FromID] = append(byDoc[ed.FromID], ed)
		byDoc[ed.ToID] = append(byDoc[ed.ToID], ed)
	}
	for i := range out {
		out[i].Links = links(byDoc[out[i].Chunk.DocumentID])
	}
	return nil
}
