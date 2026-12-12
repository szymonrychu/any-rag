package markdown

import "strings"

// Merge defaults, in estimated tokens (see EstimateTokens). The cap keeps a
// merged chunk inside one window of a 256-token embedder such as MiniLM.
const (
	DefaultMinTokens = 64
	DefaultMaxTokens = 256
)

// mergeSep joins the texts of merged chunks.
const mergeSep = "\n\n"

// Merge joins consecutive chunks of the same heading section (no heading
// between them) while the text gathered so far, or the next chunk, is under
// minTokens, as long as the joined text stays within maxTokens. A chunk that
// is already over maxTokens is never merged. The merged chunk's text is the
// part texts joined by a blank line; its lines and bytes run from the first
// part's start to the last part's end, so a citation covers every part. Its
// kind and lang are the parts' when they all agree, else paragraph and none.
// Ordinals are renumbered and hashes recomputed. minTokens <= 0 returns
// chunks unchanged.
func Merge(chunks []Chunk, minTokens, maxTokens int) []Chunk {
	if minTokens <= 0 || len(chunks) < 2 {
		return chunks
	}
	out := make([]Chunk, 0, len(chunks))
	var parts []Chunk
	size := 0 // bytes of the joined part texts
	flush := func() {
		if len(parts) > 0 {
			out = append(out, join(parts, len(out)))
		}
		parts, size = parts[:0], 0
	}
	for _, c := range chunks {
		if len(parts) > 0 {
			joined := size + len(mergeSep) + len(c.Text)
			small := estimateBytes(size) < minTokens || EstimateTokens(c.Text) < minTokens
			if c.section != parts[0].section || !small || estimateBytes(joined) > maxTokens {
				flush()
			}
		}
		if len(parts) > 0 {
			size += len(mergeSep)
		}
		parts = append(parts, c)
		size += len(c.Text)
	}
	flush()
	return out
}

// estimateBytes is EstimateTokens for a text of n bytes.
func estimateBytes(n int) int { return (n + bytesPerToken - 1) / bytesPerToken }

// join builds one chunk from consecutive parts of one section.
func join(parts []Chunk, ordinal int) Chunk {
	first, last := parts[0], parts[len(parts)-1]
	c := first
	c.Ordinal = ordinal
	if len(parts) == 1 {
		c.Hash = hashOf(c)
		return c
	}
	texts := make([]string, len(parts))
	for i, p := range parts {
		texts[i] = p.Text
		if p.Kind != c.Kind {
			c.Kind = KindParagraph
		}
		if p.Lang != c.Lang {
			c.Lang = ""
		}
	}
	c.Text = strings.Join(texts, mergeSep)
	c.EndLine, c.EndByte = last.EndLine, last.EndByte
	c.Hash = hashOf(c)
	return c
}
