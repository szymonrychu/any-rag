package search

import (
	"strings"
	"unicode/utf8"

	"github.com/szymonrychu/any-rag/internal/markdown"
)

// minWordRunes is the shortest query word BestPiece looks for.
const minWordRunes = 3

// BestPiece is the index of the piece of text that answers a hit best. [lo, hi)
// is the range that matched: only pieces overlapping it count, or all of them
// when hi is 0 or the range is not inside text. The piece holding most distinct
// query words wins, then the larger overlap with the range, then the first.
func BestPiece(text string, pieces []markdown.Piece, lo, hi int, query string) int {
	if lo < 0 || lo >= hi || hi > len(text) {
		lo, hi = 0, 0
	}
	words := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(query), func(c rune) bool { return !isWordRune(c) }) {
		if utf8.RuneCountInString(w) >= minWordRunes {
			words[w] = true
		}
	}
	best, bestWords, bestOverlap := 0, -1, -1
	for i, p := range pieces {
		overlap := max(0, min(p.End, hi)-max(p.Start, lo))
		if hi > 0 && overlap == 0 {
			continue
		}
		lower := strings.ToLower(text[p.Start:p.End])
		n := 0
		for w := range words {
			if strings.Contains(lower, w) {
				n++
			}
		}
		if n > bestWords || n == bestWords && overlap > bestOverlap {
			best, bestWords, bestOverlap = i, n, overlap
		}
	}
	return best
}
