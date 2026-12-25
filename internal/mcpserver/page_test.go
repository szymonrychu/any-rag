package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// spansOf cuts s into parts of at most 2000 bytes on rune boundaries.
func spansOf(s string) []rag.PartSpan {
	var out []rag.PartSpan
	for start := 0; start < len(s); {
		end := min(start+2000, len(s))
		for end < len(s) && !utf8.RuneStart(s[end]) {
			end--
		}
		out = append(out, rag.PartSpan{Start: start, End: end})
		start = end
	}
	return out
}

func TestPagesCoverTheTextWithinTheLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		text    string
		onePage bool
	}{
		"prose":   {strings.Repeat("the quick brown fox ", 4500), false},
		"digits":  {strings.Repeat("0123456789", 6000), false},
		"escapes": {strings.Repeat("\"<a>\"\n", 10000), false},
		"small":   {strings.Repeat("the quick brown fox ", 2000), true},
	} {
		t.Run(name, func(t *testing.T) {
			spans := spansOf(tc.text)
			var joined strings.Builder
			pages := 0
			for from := 1; from <= len(spans); pages++ {
				out, last := page(tc.text, spans, from)
				j, _ := json.Marshal(out)
				thirds := 0
				for _, c := range j[1 : len(j)-1] {
					if c == ' ' || (c|0x20 >= 'a' && c|0x20 <= 'z') {
						thirds++
					} else {
						thirds += 3
					}
				}
				if thirds > 3*answerTokens || len(j) > answerChars+2 || last < from {
					t.Fatalf("page from %d to %d: %d tokens, %d characters", from, last, thirds/3, len(j))
				}
				joined.WriteString(out)
				from = last + 1
			}
			if joined.String() != tc.text {
				t.Fatal("the pages do not join to the text")
			}
			if tc.onePage != (pages == 1) {
				t.Fatalf("%d pages", pages)
			}
		})
	}
}
