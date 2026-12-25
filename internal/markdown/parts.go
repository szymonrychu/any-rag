package markdown

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// PartBytes is the source bytes one part of a document holds at most.
const PartBytes = 2000

// Span is a half open byte range.
type Span struct{ Start, End int }

// Piece is the share of a chunk text that one part of the document holds.
type Piece struct {
	Number int
	Span
}

// breakAt returns where to cut s at or before hi: the last blank line end in
// (lo, hi], else the last line end, else the end of the last sentence, else
// the last whitespace, else the last rune start at or below hi (which may be
// at or below lo).
func breakAt(s string, lo, hi int) int {
	hi = min(hi, len(s))
	line, sentence, space := -1, -1, -1
	for p := hi; p > max(lo, 0); p-- {
		switch {
		case s[p-1] == '\n':
			if p >= 2 && s[p-2] == '\n' {
				return p
			}
			if line < 0 {
				line = p
			}
		case sentence < 0 && p < len(s) && s[p] == ' ' && strings.IndexByte(".!?", s[p-1]) >= 0:
			sentence = p
		case space < 0 && (p == len(s) || utf8.RuneStart(s[p])):
			if r, _ := utf8.DecodeLastRuneInString(s[:p]); unicode.IsSpace(r) {
				space = p
			}
		}
	}
	for _, p := range []int{line, sentence, space} {
		if p >= 0 {
			return p
		}
	}
	for hi > 0 && hi < len(s) && !utf8.RuneStart(s[hi]) {
		hi--
	}
	return hi
}

// SplitN cuts s into exactly n contiguous spans that cover it, each cut at the
// best break within a quarter of a piece of its even position. Spans may be
// empty when s is shorter than n.
func SplitN(s string, n int) []Span {
	n = max(n, 1)
	out := make([]Span, n)
	quarter := len(s) / n / 4
	prev := 0
	for i := 1; i < n; i++ {
		at := i * len(s) / n
		cut := max(breakAt(s, at-quarter, at+quarter), prev)
		out[i-1] = Span{prev, cut}
		prev = cut
	}
	out[n-1] = Span{prev, len(s)}
	return out
}

// partCount is the parts a chunk of n source bytes is.
func partCount(n int) int { return max(1, (n+PartBytes-1)/PartBytes) }

// gapParts is the parts the source between two chunks is on its own.
func gapParts(from, to int) int { return max(0, to-from) / PartBytes }

// Number numbers the parts of a document of size source bytes: pieces[i] are
// the pieces of chunks[i] (in ordinal order) with their part numbers, total the
// number of parts, at least 1. A chunk inside the source range of an earlier
// one adds no part: its pieces take the numbers of the parts holding them.
func Number(size int, chunks []Chunk) (pieces [][]Piece, total int) {
	pieces = make([][]Piece, len(chunks))
	var own []int // the chunks with parts of their own
	prev := 0
	for i, c := range chunks {
		spans := SplitN(c.Text, partCount(c.EndByte-c.StartByte))
		ps := make([]Piece, len(spans))
		if c.EndByte <= prev {
			for j, s := range spans {
				at := min(c.StartByte+s.Start, c.EndByte-1)
				ps[j] = Piece{numberAt(chunks, pieces, own, at), s}
			}
		} else {
			total += gapParts(prev, c.StartByte)
			for j, s := range spans {
				total++
				ps[j] = Piece{total, s}
			}
			prev = c.EndByte
			own = append(own, i)
		}
		pieces[i] = ps
	}
	total += gapParts(prev, size)
	return pieces, max(total, 1)
}

// numberAt is the part holding source byte at, found in the last chunk with
// parts of its own that starts at or before it.
func numberAt(chunks []Chunk, pieces [][]Piece, own []int, at int) int {
	for _, i := range slices.Backward(own) {
		if off := at - chunks[i].StartByte; off >= 0 {
			for _, p := range pieces[i] {
				if off < p.End {
					return p.Number
				}
			}
			return pieces[i][len(pieces[i])-1].Number
		}
	}
	return 1
}

// Parts returns the source span of each part of src, parts 1 to total of
// Number. The spans are contiguous and cover src: the bytes between chunks go
// to the part after them, those past the last chunk to the last part.
func Parts(src string, chunks []Chunk) []Span {
	var out []Span
	add := func(from, to, n int) {
		for _, s := range SplitN(src[from:to], n) {
			out = append(out, Span{from + s.Start, from + s.End})
		}
	}
	prev := 0
	for _, c := range chunks {
		// Clamped: the content may have changed since the chunks were read.
		end := min(c.EndByte, len(src))
		if end <= prev {
			continue
		}
		start := min(max(c.StartByte, 0), end)
		from := prev
		if g := gapParts(prev, start); g > 0 {
			add(prev, start, g)
			from = start
		}
		first := len(out)
		add(max(start, from), end, partCount(c.EndByte-c.StartByte))
		out[first].Start = from
		prev = end
	}
	switch t := gapParts(prev, len(src)); {
	case t > 0:
		add(prev, len(src), t)
	case len(out) == 0:
		out = []Span{{0, len(src)}}
	default:
		out[len(out)-1].End = len(src)
	}
	return out
}
