package search_test

import (
	"math"
	"slices"
	"testing"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/search"
)

func TestFuseRewardsChunksRankedByBothListsAndTruncates(t *testing.T) {
	got := search.Fuse(3, []rag.ChunkID{"a", "b", "c"}, []rag.ChunkID{"c", "b", "d"})
	var ids []rag.ChunkID
	for _, f := range got {
		ids = append(ids, f.ChunkID)
	}
	if want := []rag.ChunkID{"c", "b", "a"}; !slices.Equal(ids, want) {
		t.Errorf("order = %v, want %v", ids, want)
	}
	if want := 1.0/63 + 1.0/61; math.Abs(got[0].Score-want) > 1e-12 {
		t.Errorf("score of c = %v, want %v", got[0].Score, want)
	}
}

func TestFuseOfOneListKeepsItsOrderAndCountsDuplicatesOnce(t *testing.T) {
	got := search.Fuse(0, []rag.ChunkID{"x", "y", "x", "z"})
	if len(got) != 3 || got[0].ChunkID != "x" || got[1].ChunkID != "y" || got[2].ChunkID != "z" {
		t.Errorf("fused = %v", got)
	}
	if want := 1.0 / 61; math.Abs(got[0].Score-want) > 1e-12 {
		t.Errorf("duplicate counted twice: score = %v, want %v", got[0].Score, want)
	}
}
