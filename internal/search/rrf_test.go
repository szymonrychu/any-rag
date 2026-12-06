package search_test

import (
	"math"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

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

func TestSnippetCentresOnTheBestQueryMatchAndStaysBounded(t *testing.T) {
	long := strings.Repeat("filler words go here. ", 40)
	for _, tc := range []struct {
		name, text, query string
		contains          []string
		prefix, suffix    string
	}{
		{"short text is kept whole with whitespace collapsed", "Dogs bark\n\nat   the postman.", "postman", []string{"Dogs bark at the postman."}, "", ""},
		{"match in the middle is windowed with markers", long + "the postman arrives. " + long, "Postman", []string{"postman arrives"}, "...", "..."},
		{"no match falls back to the chunk start", long + "tail", "zebra", []string{"filler words"}, "", "..."},
		{"short query word does not match inside another word", long + "this is a note. " + long + "the postman arrives. " + long, "what is postman", []string{"postman arrives"}, "...", "..."},
		{"punctuation on a query word is trimmed", long + "the postman arrives. " + long, "postman?", []string{"postman arrives"}, "...", "..."},
		{"unspaced script falls back to a substring match", strings.Repeat("あいうえお", 60) + "郵便配達員が来る" + strings.Repeat("かきくけこ", 60), "配達", []string{"配達員"}, "...", "..."},
		{"blank query falls back to the chunk start", "alpha beta", "  ", []string{"alpha beta"}, "", ""},
		{"multibyte text is cut on rune boundaries", strings.Repeat("é", 500), "x", nil, "", "..."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := search.Snippet(tc.text, tc.query)
			if !utf8.ValidString(got) || utf8.RuneCountInString(got) > 210 || strings.ContainsAny(got, "\n\t") {
				t.Fatalf("snippet %q is not a bounded single-line valid string", got)
			}
			for _, c := range tc.contains {
				if !strings.Contains(got, c) {
					t.Errorf("snippet %q lacks %q", got, c)
				}
			}
			if !strings.HasPrefix(got, tc.prefix) || !strings.HasSuffix(got, tc.suffix) {
				t.Errorf("snippet %q: want prefix %q suffix %q", got, tc.prefix, tc.suffix)
			}
			if tc.prefix == "" && strings.HasPrefix(got, "...") || tc.suffix == "" && strings.HasSuffix(got, "...") {
				t.Errorf("snippet %q has an unexpected marker", got)
			}
		})
	}
}
