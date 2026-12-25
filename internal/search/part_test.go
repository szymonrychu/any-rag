package search_test

import (
	"testing"

	"github.com/szymonrychu/any-rag/internal/markdown"
	"github.com/szymonrychu/any-rag/internal/search"
)

func TestBestPiece(t *testing.T) {
	text := "alpha beta gamma. delta zebra omega. sigma kappa theta."
	pieces := []markdown.Piece{{Number: 1, Span: markdown.Span{Start: 0, End: 18}}, {Number: 2, Span: markdown.Span{Start: 18, End: 37}}, {Number: 3, Span: markdown.Span{Start: 37, End: len(text)}}}
	for name, c := range map[string]struct {
		lo, hi int
		query  string
		want   int
	}{
		"words in the second piece":  {0, 0, "Zebra omega", 1},
		"words inside the range win": {0, 37, "zebra", 1},
		"no words, larger overlap":   {15, 30, "nothing", 1},
		"no words and no range":      {0, 0, "nothing", 0},
		"range outside the text":     {10, 500, "kappa", 2},
	} {
		if got := search.BestPiece(text, pieces, c.lo, c.hi, c.query); got != c.want {
			t.Errorf("%s: piece %d, want %d", name, got, c.want)
		}
	}
}
