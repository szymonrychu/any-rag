package markdown

import (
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

type span struct{ start, end int }

// Windows splits the embedded text of c into windows of at most maxTokens
// estimated tokens, consecutive windows sharing about overlap tokens. Splits
// fall on whitespace; a single word longer than a window is cut at rune
// boundaries. Every window starts with the heading path unless the path alone
// would take more than half the limit. A chunk that fits, or maxTokens <= 0,
// yields one window: the embed text.
func (c Chunk) Windows(maxTokens, overlap int) []string {
	full := c.EmbedText()
	if maxTokens <= 0 || EstimateTokens(full) <= maxTokens {
		return []string{full}
	}
	limit := maxTokens * bytesPerToken
	prefix := ""
	if c.HeadingPath != "" && EstimateTokens(c.HeadingPath+"\n\n") <= maxTokens/2 {
		prefix = c.HeadingPath + "\n\n"
	}
	budget := max(limit-len(prefix), bytesPerToken)
	keep := min(max(overlap, 0)*bytesPerToken, budget/2)

	words := splitWords(c.Text, budget)
	var out []string
	for i := 0; i < len(words); {
		j := i
		for j+1 < len(words) && words[j+1].end-words[i].start <= budget {
			j++
		}
		out = append(out, prefix+c.Text[words[i].start:words[j].end])
		if j == len(words)-1 {
			break
		}
		next := i + 1
		for next <= j && words[j].end-words[next].start > keep {
			next++
		}
		i = max(next, i+1)
	}
	return out
}

// splitWords returns the byte spans of the whitespace separated words of s,
// cutting any word longer than limit bytes at rune boundaries.
func splitWords(s string, limit int) []span {
	var words []span
	start := -1
	flush := func(end int) {
		for start < end {
			stop := min(start+limit, end)
			for stop < end && !utf8.RuneStart(s[stop]) {
				stop--
			}
			if stop <= start {
				stop = end
			}
			words = append(words, span{start, stop})
			start = stop
		}
		start = -1
	}
	for i, r := range s {
		switch {
		case unicode.IsSpace(r) && start >= 0:
			flush(i)
		case !unicode.IsSpace(r) && start < 0:
			start = i
		}
	}
	if start >= 0 {
		flush(len(s))
	}
	return words
}
