package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// Similar limits: neighbours per document and documents per request.
const (
	defaultSimilarK   = 3
	maxSimilarK       = 10
	defaultSimilarMin = 0.5
	maxSimilarDocs    = 200
)

// Similar compares the mean chunk vectors of the readable documents of
// req.Docs within each embedding space and keeps each document's K nearest
// others at or above Min, every pair once.
func (e *Engine) Similar(ctx context.Context, p rag.Principal, req rag.SimilarRequest) ([]rag.SimilarLink, error) {
	if len(req.Docs) > maxSimilarDocs {
		return nil, fmt.Errorf("similar: at most %d documents: %w", maxSimilarDocs, rag.ErrInvalid)
	}
	k := req.K
	if k < 1 {
		k = defaultSimilarK
	}
	k = min(k, maxSimilarK)
	floor := req.Min
	if floor <= 0 {
		floor = defaultSimilarMin
	}
	cols, err := e.st.ListCollections(ctx, p)
	if err != nil {
		return nil, err
	}
	space := map[string]rag.SpaceID{}
	for _, c := range cols {
		space[c.Name] = c.SpaceID
	}
	type docVec struct {
		ref   rag.DocRef
		space rag.SpaceID
		v     []float32
	}
	var docs []docVec
	seen := map[rag.DocRef]bool{}
	for _, ref := range req.Docs {
		sp, ok := space[ref.Collection]
		if !ok || seen[ref] {
			continue
		}
		seen[ref] = true
		v, err := e.docVector(ctx, p, ref)
		if err != nil {
			return nil, err
		}
		if v != nil {
			docs = append(docs, docVec{ref, sp, v})
		}
	}
	type pair struct{ a, b rag.DocRef }
	best := map[pair]float64{}
	for i, d := range docs {
		var cand []rag.SimilarLink
		for j, o := range docs {
			if i == j || o.space != d.space || len(o.v) != len(d.v) {
				continue
			}
			if s := dot(d.v, o.v); s >= floor {
				cand = append(cand, rag.SimilarLink{From: d.ref, To: o.ref, Score: s})
			}
		}
		sort.Slice(cand, func(x, y int) bool { return cand[x].Score > cand[y].Score })
		for _, c := range cand[:min(k, len(cand))] {
			a, b := c.From, c.To
			if refLess(b, a) {
				a, b = b, a
			}
			best[pair{a, b}] = c.Score
		}
	}
	out := make([]rag.SimilarLink, 0, len(best))
	for pr, s := range best {
		out = append(out, rag.SimilarLink{From: pr.a, To: pr.b, Score: math.Round(s*1000) / 1000})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		if out[i].From != out[j].From {
			return refLess(out[i].From, out[j].From)
		}
		return refLess(out[i].To, out[j].To)
	})
	return out, nil
}

// docVector is the normalized mean of every window vector of the document's
// chunks, nil when it has none yet (not embedded) or is not readable.
func (e *Engine) docVector(ctx context.Context, p rag.Principal, ref rag.DocRef) ([]float32, error) {
	chunks, err := e.st.ListChunks(ctx, p, ref)
	if errors.Is(err, rag.ErrNotFound) || errors.Is(err, rag.ErrForbidden) {
		return nil, nil
	}
	if err != nil || len(chunks) == 0 {
		return nil, err
	}
	hashes := make([]string, len(chunks))
	for i, c := range chunks {
		hashes[i] = c.ChunkHash
	}
	es, err := e.st.ListEmbeddings(ctx, p, ref.Collection, hashes)
	if err != nil || len(es) == 0 {
		return nil, err
	}
	sum := make([]float64, len(es[0].Vector))
	for _, em := range es {
		if len(em.Vector) != len(sum) {
			continue
		}
		for i, x := range em.Vector {
			sum[i] += float64(x)
		}
	}
	var norm float64
	for _, x := range sum {
		norm += x * x
	}
	if norm == 0 {
		return nil, nil
	}
	norm = math.Sqrt(norm)
	v := make([]float32, len(sum))
	for i, x := range sum {
		v[i] = float32(x / norm)
	}
	return v, nil
}

func dot(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

func refLess(a, b rag.DocRef) bool {
	if a.Collection != b.Collection {
		return a.Collection < b.Collection
	}
	return a.Path < b.Path
}
