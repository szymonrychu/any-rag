package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// Similar limits: neighbours per document, documents and vectors per request.
const (
	defaultSimilarK   = 3
	maxSimilarK       = 10
	defaultSimilarMin = 0.52
	maxSimilarDocs    = 200
	maxSimilarVectors = 4096
)

// Similar compares the readable documents of req.Docs within each embedding
// space by their best pair of windows and keeps each document's K nearest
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
	type doc struct {
		ref     rag.DocRef
		space   rag.SpaceID
		hashes  []string
		vectors [][]float32
	}
	var docs []doc
	seen := map[rag.DocRef]bool{}
	for _, ref := range req.Docs {
		sp, ok := space[ref.Collection]
		if !ok || seen[ref] {
			continue
		}
		seen[ref] = true
		hashes, err := e.docHashes(ctx, p, ref)
		if err != nil {
			return nil, err
		}
		if len(hashes) > 0 {
			docs = append(docs, doc{ref: ref, space: sp, hashes: hashes})
		}
	}
	counts := make([]int, len(docs))
	for i, d := range docs {
		counts[i] = len(d.hashes)
	}
	most := sharedCap(counts, maxSimilarVectors)
	for i, d := range docs {
		if docs[i].vectors, err = e.docVectors(ctx, p, d.ref, d.hashes, most); err != nil {
			return nil, err
		}
		counts[i] = len(docs[i].vectors)
	}
	// Long chunks have several windows: cap again on the vectors read.
	most = sharedCap(counts, maxSimilarVectors)
	for i := range docs {
		docs[i].vectors = fold(docs[i].vectors, most)
	}
	// scores[i][j-i-1] is the score of the pair i < j, NaN when not comparable.
	scores := make([][]float64, len(docs))
	var row atomic.Int64
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := int(row.Add(1)) - 1; i < len(docs) && ctx.Err() == nil; i = int(row.Add(1)) - 1 {
				scores[i] = make([]float64, len(docs)-i-1)
				d := docs[i]
				for j, o := range docs[i+1:] {
					scores[i][j] = math.NaN()
					if o.space == d.space && len(d.vectors) > 0 && len(o.vectors) > 0 && len(o.vectors[0]) == len(d.vectors[0]) {
						scores[i][j] = bestPair(d.vectors, o.vectors)
					}
				}
			}
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type pair struct{ a, b rag.DocRef }
	best := map[pair]float64{}
	for i, d := range docs {
		var cand []rag.SimilarLink
		for j, o := range docs {
			if i == j {
				continue
			}
			if s := scores[min(i, j)][max(i, j)-min(i, j)-1]; s >= floor {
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

// docHashes are the chunk hashes of a readable document in document order,
// none when it is missing or unreadable.
func (e *Engine) docHashes(ctx context.Context, p rag.Principal, ref rag.DocRef) ([]string, error) {
	chunks, err := e.st.ListChunks(ctx, p, ref)
	if errors.Is(err, rag.ErrNotFound) || errors.Is(err, rag.ErrForbidden) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var hashes []string
	for _, c := range chunks {
		if !slices.Contains(hashes, c.ChunkHash) {
			hashes = append(hashes, c.ChunkHash)
		}
	}
	return hashes, nil
}

// docVectors are the normalized window vectors of the chunk hashes, in their
// order, folded to at most most; none when the document is not embedded.
func (e *Engine) docVectors(ctx context.Context, p rag.Principal, ref rag.DocRef, hashes []string, most int) ([][]float32, error) {
	es, err := e.st.ListEmbeddings(ctx, p, ref.Collection, hashes)
	if err != nil {
		return nil, err
	}
	at := make(map[string]int, len(hashes))
	for i, h := range hashes {
		at[h] = i
	}
	slices.SortStableFunc(es, func(a, b store.Embedding) int { return at[a.ChunkHash] - at[b.ChunkHash] })
	var out [][]float32
	for _, em := range es {
		if len(em.Vector) != len(es[0].Vector) {
			continue
		}
		if v := normalize(em.Vector); v != nil {
			out = append(out, v)
		}
	}
	return fold(out, most), nil
}

// sharedCap is the most each count may keep so that all together keep at most
// total.
func sharedCap(counts []int, total int) int {
	most := total
	for ; most > 1; most-- {
		sum := 0
		for _, n := range counts {
			sum += min(n, most)
		}
		if sum <= total {
			break
		}
	}
	return most
}

// fold averages neighbouring vectors into most normalized means; at or under
// most they are returned as they are.
func fold(vectors [][]float32, most int) [][]float32 {
	if len(vectors) <= most {
		return vectors
	}
	out := make([][]float32, 0, most)
	for i := range most {
		group := vectors[i*len(vectors)/most : (i+1)*len(vectors)/most]
		sum := make([]float32, len(group[0]))
		for _, v := range group {
			for j, x := range v {
				sum[j] += x
			}
		}
		if v := normalize(sum); v != nil {
			out = append(out, v)
		}
	}
	return out
}

// normalize returns v scaled to length 1, nil for a zero vector.
func normalize(v []float32) []float32 {
	var norm float64
	for _, x := range v {
		norm += float64(x) * float64(x)
	}
	if norm == 0 {
		return nil
	}
	norm = math.Sqrt(norm)
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) / norm)
	}
	return out
}

// bestPair is the highest cosine between a vector of a and one of b, all of one
// length and normalized.
func bestPair(a, b [][]float32) float64 {
	best := float32(-1)
	for _, x := range a {
		for _, y := range b {
			best = max(best, dot(x, y))
		}
	}
	return min(float64(best), 1)
}

// dot is unrolled by four: the pairs of Similar spend their time here.
func dot(a, b []float32) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		x, y := a[i:i+4:i+4], b[i:i+4:i+4]
		s0 += x[0] * y[0]
		s1 += x[1] * y[1]
		s2 += x[2] * y[2]
		s3 += x[3] * y[3]
	}
	for ; i < len(a); i++ {
		s0 += a[i] * b[i]
	}
	return s0 + s1 + s2 + s3
}

func refLess(a, b rag.DocRef) bool {
	if a.Collection != b.Collection {
		return a.Collection < b.Collection
	}
	return a.Path < b.Path
}
