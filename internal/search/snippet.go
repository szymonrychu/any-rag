package search

import (
	"strings"
	"unicode"
)

// snippetRunes bounds the excerpt of Snippet, markers excluded.
const snippetRunes = 200

// Snippet returns a short single-line excerpt of a chunk's text for a hit:
// a window of about snippetRunes runes around the first whole-word occurrence
// of the longest query word found (case-insensitive, surrounding punctuation
// of query words ignored), or the start of the text when none is. Whitespace is
// collapsed, cuts fall on rune boundaries and a cut edge carries "...".
func Snippet(text, query string) string {
	r := []rune(strings.Join(strings.Fields(text), " "))
	if len(r) <= snippetRunes {
		return string(r)
	}
	lower := []rune(strings.ToLower(string(r)))
	if len(lower) != len(r) { // case folding changed the length: no safe offsets
		lower = r
	}
	start, best := 0, 0
	var longest []rune
	for _, w := range strings.Fields(strings.ToLower(query)) {
		w = strings.TrimFunc(w, func(c rune) bool { return !isWordRune(c) })
		wr := []rune(w)
		if len(wr) > len(longest) {
			longest = wr
		}
		if len(wr) <= best {
			continue
		}
		if i := indexWord(lower, wr); i >= 0 {
			start, best = max(0, i-snippetRunes/4), len(wr)
		}
	}
	if best == 0 && len(longest) > 0 { // unspaced scripts: plain substring match
		if i := strings.Index(string(lower), string(longest)); i >= 0 {
			start = max(0, len([]rune(string(lower)[:i]))-snippetRunes/4)
		}
	}
	end := min(len(r), start+snippetRunes)
	start = max(0, end-snippetRunes)
	out := string(r[start:end])
	if start > 0 {
		out = "..." + out
	}
	if end < len(r) {
		out += "..."
	}
	return out
}

func isWordRune(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) }

// indexWord is the index of the first occurrence of w in s not embedded in a
// longer word, or -1.
func indexWord(s, w []rune) int {
	for i := 0; i+len(w) <= len(s); i++ {
		if string(s[i:i+len(w)]) != string(w) {
			continue
		}
		if i > 0 && isWordRune(s[i-1]) || i+len(w) < len(s) && isWordRune(s[i+len(w)]) {
			continue
		}
		return i
	}
	return -1
}
