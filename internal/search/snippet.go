package search

import "strings"

// snippetRunes bounds the excerpt of Snippet, markers excluded.
const snippetRunes = 200

// Snippet returns a short single-line excerpt of a chunk's text for a hit:
// a window of about snippetRunes runes around the first query word found
// (case-insensitive), or the start of the text when none is. Whitespace is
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
	start := 0
	for _, w := range strings.Fields(strings.ToLower(query)) {
		if i := indexRunes(lower, []rune(w)); i >= 0 {
			start = max(0, i-snippetRunes/4)
			break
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

// indexRunes is the index of the first occurrence of sub in s, or -1.
func indexRunes(s, sub []rune) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if string(s[i:i+len(sub)]) == string(sub) {
			return i
		}
	}
	return -1
}
