package store

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// WindowMatch is one window returned by a nearest-neighbour scan, joined to a
// chunk the caller may read. A window whose hash several chunks share appears
// once per chunk.
type WindowMatch struct {
	ChunkHash  string
	Window     int
	ChunkID    rag.ChunkID
	DocumentID rag.DocumentID
	Distance   float64 // cosine distance, 1 - similarity
	Start, End int     // the window's bytes of the chunk text
}

// TopChunks scores each chunk by its best window and returns the k best,
// highest score first, ties by chunk id.
func TopChunks(ms []WindowMatch, k int) []VectorHit {
	best := map[rag.ChunkID]VectorHit{}
	for _, m := range ms {
		h, ok := best[m.ChunkID]
		if score := 1 - m.Distance; !ok || score > h.Score {
			best[m.ChunkID] = VectorHit{ChunkID: m.ChunkID, DocumentID: m.DocumentID, Score: score, Start: m.Start, End: m.End}
		}
	}
	hits := make([]VectorHit, 0, len(best))
	for _, h := range best {
		hits = append(hits, h)
	}
	slices.SortFunc(hits, func(a, b VectorHit) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.ChunkID, b.ChunkID))
	})
	return hits[:min(k, len(hits))]
}

// NearestChunks over-fetches windows from an index scan until they cover k
// chunks: fetch returns the matches of the limit nearest readable windows, and
// the limit doubles (from 4k) while the scan filled it but yielded fewer than
// k chunks. A limit is never above ceiling (0: no ceiling); ok is false when
// the ceiling stopped the search before the answer was complete.
func NearestChunks(k, ceiling int, fetch func(limit int) ([]WindowMatch, error)) (hits []VectorHit, ok bool, err error) {
	for limit := 4 * k; ; limit *= 2 {
		if ceiling > 0 {
			limit = min(limit, ceiling)
		}
		ms, err := fetch(limit)
		if err != nil {
			return nil, false, err
		}
		hits = TopChunks(ms, k)
		switch {
		case len(hits) == k || CountWindows(ms) < limit:
			return hits, true, nil
		case limit == ceiling:
			return nil, false, nil
		}
	}
}

// CountWindows counts the distinct windows among matches.
func CountWindows(ms []WindowMatch) int {
	type window struct {
		hash string
		n    int
	}
	seen := map[window]bool{}
	for _, m := range ms {
		seen[window{m.ChunkHash, m.Window}] = true
	}
	return len(seen)
}

// CheckDims reports a vector whose length differs from the space's dimensions.
func CheckDims(space rag.SpaceID, dims int, v []float32) error {
	if len(v) != dims {
		return fmt.Errorf("space %d: vector has %d dimensions, want %d", space, len(v), dims)
	}
	return nil
}
