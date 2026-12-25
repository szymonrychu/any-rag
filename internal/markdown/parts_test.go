package markdown

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func parsed(t *testing.T, src string) []Chunk {
	t.Helper()
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return Merge(doc.Chunks, DefaultMinTokens, DefaultMaxTokens)
}

func TestPartsCoverTheDocumentAndMatchNumber(t *testing.T) {
	prose := strings.Repeat("lorem ipsum dolor sit amet. ", 322)
	for name, src := range map[string]string{
		"short":                         "# Title\n\nA short paragraph.\n",
		"headings and front matter":     "---\ntitle: x\n---\n\n# A\n\nfirst\n\n## B\n\nsecond\n",
		"long paragraph":                "# A\n\n" + prose + "\n",
		"two byte letters, no space":    strings.Repeat("ż", 4500),
		"table":                         "| a | b |\n| - | - |\n" + strings.Repeat("| alpha | beta |\n", 300),
		"block quote":                   strings.Repeat("> quoted words here\n>\n", 300),
		"headings only":                 strings.Repeat("## a heading\n\n", 360),
		"empty":                         "",
		"long gap and tail around text": strings.Repeat("## h\n\n", 700) + "text\n\n" + strings.Repeat("## t\n\n", 700),
	} {
		t.Run(name, func(t *testing.T) {
			src := string(Normalize([]byte(src)))
			chunks := parsed(t, src)
			spans := Parts(src, chunks)
			pieces, total := Number(len(src), chunks)
			var joined strings.Builder
			for _, s := range spans {
				if !utf8.RuneStart((src + " ")[s.Start]) {
					t.Errorf("cut %d is inside a rune", s.Start)
				}
				joined.WriteString(src[s.Start:s.End])
			}
			if joined.String() != src || len(spans) != total {
				t.Fatalf("%d spans for %d parts, joined %d of %d bytes", len(spans), total, joined.Len(), len(src))
			}
			for i, c := range chunks {
				if c.Kind != KindParagraph || src[c.StartByte:c.EndByte] != c.Text {
					continue
				}
				for _, p := range pieces[i] {
					s := spans[p.Number-1]
					if !strings.Contains(src[s.Start:s.End], c.Text[p.Start:p.End]) {
						t.Errorf("part %d does not hold piece %v of chunk %d", p.Number, p.Span, i)
					}
				}
			}
		})
	}
}

func TestAChunkInsideAnotherGetsThePartThatHoldsIt(t *testing.T) {
	src := strings.Repeat("five ", 1000)
	outer := Chunk{Text: src, EndByte: len(src)}
	inner := Chunk{Text: src[4200:4300], StartByte: 4200, EndByte: 4300}
	pieces, total := Number(len(src), []Chunk{outer, inner})
	spans := Parts(src, []Chunk{outer, inner})
	want := 1 + slices.IndexFunc(spans, func(s Span) bool { return s.Start <= 4200 && 4200 < s.End })
	if got := pieces[1][0].Number; got != want || total != len(pieces[0]) || len(spans) != total {
		t.Fatalf("number %d, want %d; total %d, spans %d", got, want, total, len(spans))
	}
}
