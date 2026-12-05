// Package search combines ranked lists into search results. It knows chunk
// ids only, so the engine can feed it any store's lists.
package search

import (
	"cmp"
	"slices"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// RRFK is the reciprocal rank fusion constant (Cormack et al. 2009).
const RRFK = 60

// Fused is a chunk with its reciprocal rank fusion score.
type Fused struct {
	ChunkID rag.ChunkID
	Score   float64
}

// Fuse merges ranked lists (best first) by reciprocal rank fusion: a chunk
// scores the sum of 1/(RRFK+rank) over the lists that contain it, rank
// starting at 1. It returns the limit best, ties by chunk id; limit <= 0
// returns all. Only ranks matter, so lists with unrelated score scales
// (cosine similarity, bm25) fuse without normalisation.
func Fuse(limit int, lists ...[]rag.ChunkID) []Fused {
	score := map[rag.ChunkID]float64{}
	for _, l := range lists {
		seen := map[rag.ChunkID]bool{}
		rank := 0
		for _, id := range l {
			if seen[id] {
				continue
			}
			seen[id] = true
			rank++
			score[id] += 1 / float64(RRFK+rank)
		}
	}
	out := make([]Fused, 0, len(score))
	for id, s := range score {
		out = append(out, Fused{id, s})
	}
	slices.SortFunc(out, func(a, b Fused) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.ChunkID, b.ChunkID))
	})
	if limit > 0 && limit < len(out) {
		out = out[:limit]
	}
	return out
}
