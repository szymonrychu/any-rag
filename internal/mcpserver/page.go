package mcpserver

import (
	"encoding/json"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// The limit of the document text in one tool answer: agent harnesses cut or
// set aside larger ones.
const (
	answerTokens = 18000 // estimated: letters and spaces a third per byte, any other byte one
	answerChars  = 44000 // of the JSON text
)

// budget is what is left of one answer, tokens counted in thirds.
type budget struct{ thirds, chars int }

func newBudget() budget { return budget{thirds: 3 * answerTokens, chars: answerChars} }

// take takes the JSON text s; false, and nothing taken, when it does not fit.
func (b *budget) take(s string) bool {
	thirds := 0
	for i := range len(s) {
		if c := s[i]; c == ' ' || (c|0x20 >= 'a' && c|0x20 <= 'z') {
			thirds++
		} else {
			thirds += 3
		}
	}
	if thirds > b.thirds || len(s) > b.chars {
		return false
	}
	b.thirds -= thirds
	b.chars -= len(s)
	return true
}

// jsonText is v as it stands in an answer; tool outputs always marshal.
func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// escaped is s as it stands inside a JSON string.
func escaped(s string) string {
	j := jsonText(s)
	return j[1 : len(j)-1]
}

// fits tells whether one answer holds the whole of text.
func fits(text string) bool {
	b := newBudget()
	return b.take(escaped(text))
}

// page returns the text of parts from..last (spans are the bytes of parts 1
// on); at least one part.
func page(text string, spans []rag.PartSpan, from int) (out string, last int) {
	if len(spans) == 0 {
		return text, from
	}
	b := newBudget()
	last = from
	for i := from; i <= len(spans); i++ {
		if !b.take(escaped(text[spans[i-1].Start:spans[i-1].End])) {
			break
		}
		last = i
	}
	return text[spans[from-1].Start:spans[last-1].End], last
}
