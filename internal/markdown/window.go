package markdown

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// bytesPerToken is the token estimate: one token per three UTF-8 bytes, a
// conservative average for English, code and tables that needs no tokenizer.
const bytesPerToken = 3

// EstimateTokens returns the estimated token count of s.
func EstimateTokens(s string) int {
	return (len(s) + bytesPerToken - 1) / bytesPerToken
}

// Window is one window of a chunk: the text to embed, and the span of
// Chunk.Text it holds (without the heading prefix).
type Window struct {
	Text string
	Span
}

// Windows splits the embedded text of c into windows of at most maxTokens
// estimated tokens, consecutive windows sharing about overlap tokens. A window
// that does not end the text ends at the best break in the second half of its
// budget (see breakAt), so a word longer than that is cut at rune boundaries.
// Every window starts with the heading path unless the path alone would take
// more than half the limit. A chunk that fits, or maxTokens <= 0, yields one
// window: the embed text.
func (c Chunk) Windows(maxTokens, overlap int) []Window {
	full := c.EmbedText()
	if maxTokens <= 0 || EstimateTokens(full) <= maxTokens {
		return []Window{{full, Span{0, len(c.Text)}}}
	}
	limit := maxTokens * bytesPerToken
	prefix := ""
	if c.HeadingPath != "" && EstimateTokens(c.HeadingPath+"\n\n") <= maxTokens/2 {
		prefix = c.HeadingPath + "\n\n"
	}
	budget := max(limit-len(prefix), bytesPerToken)
	keep := min(max(overlap, 0)*bytesPerToken, budget/2)

	s := c.Text
	last := len(strings.TrimRightFunc(s, unicode.IsSpace))
	var out []Window
	for start := skipSpace(s, 0); start < last; {
		end := last
		if last-start > budget {
			// Whitespace past the budget is trimmed off the window anyway.
			hi := skipSpace(s, start+budget)
			end = len(strings.TrimRightFunc(s[:breakAt(s, start+budget/2, hi)], unicode.IsSpace))
			if end <= start { // a rune wider than the budget
				_, n := utf8.DecodeRuneInString(s[start:])
				end = start + n
			}
		}
		out = append(out, Window{prefix + s[start:end], Span{start, end}})
		if end == last {
			break
		}
		next := end
		for i := max(start+1, end-keep); i < end; i++ {
			if wordStart(s, i) {
				next = i
				break
			}
		}
		start = skipSpace(s, next)
	}
	return out
}

// skipSpace returns the first offset at or after i that is not whitespace.
func skipSpace(s string, i int) int {
	return len(s) - len(strings.TrimLeftFunc(s[i:], unicode.IsSpace))
}

// wordStart reports whether a word starts at byte i > 0 of s.
func wordStart(s string, i int) bool {
	r, _ := utf8.DecodeRuneInString(s[i:])
	before, _ := utf8.DecodeLastRuneInString(s[:i])
	return utf8.RuneStart(s[i]) && !unicode.IsSpace(r) && unicode.IsSpace(before)
}
