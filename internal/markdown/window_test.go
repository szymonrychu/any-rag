package markdown

import (
	"strings"
	"testing"
)

func TestShortChunkIsOneWindowOfEmbedText(t *testing.T) {
	c := Chunk{HeadingPath: "A > B", Text: "short text"}
	w := c.Windows(256, 32)
	if len(w) != 1 || w[0] != c.EmbedText() {
		t.Fatalf("got %q", w)
	}
}

func TestLongParagraphYieldsOverlappingWindowsWithinLimit(t *testing.T) {
	words := make([]string, 400)
	for i := range words {
		words[i] = "w" + strings.Repeat("x", i%5) + string(rune('a'+i%26))
	}
	text := strings.Join(words, " ")
	c := Chunk{HeadingPath: "Head", Text: text}
	const limit, overlap = 64, 16
	ws := c.Windows(limit, overlap)
	if len(ws) < 3 {
		t.Fatalf("want several windows, got %d", len(ws))
	}
	for i, w := range ws {
		if EstimateTokens(w) > limit {
			t.Errorf("window %d has %d tokens over limit %d", i, EstimateTokens(w), limit)
		}
		if !strings.HasPrefix(w, "Head\n\n") {
			t.Errorf("window %d lacks heading path", i)
		}
	}
	// overlap: the trailing words of window i are exactly the leading words of window i+1
	for i := 0; i+1 < len(ws); i++ {
		a := strings.Fields(strings.TrimPrefix(ws[i], "Head\n\n"))
		b := strings.Fields(strings.TrimPrefix(ws[i+1], "Head\n\n"))
		n := 0
		for k := 1; k <= min(len(a), len(b)); k++ {
			if strings.Join(a[len(a)-k:], " ") == strings.Join(b[:k], " ") {
				n = k
			}
		}
		if n == 0 {
			t.Fatalf("windows %d and %d share no words: %q | %q", i, i+1, a, b)
		}
		if got := EstimateTokens(strings.Join(b[:n], " ")); got > overlap+1 {
			t.Errorf("windows %d and %d overlap %q is %d tokens, want <= %d", i, i+1, b[:n], got, overlap)
		}
	}
	last := strings.Fields(ws[len(ws)-1])
	if last[len(last)-1] != words[len(words)-1] {
		t.Errorf("tail dropped: %q", last[len(last)-1])
	}
}

func TestWindowsWithoutLimitIsSingle(t *testing.T) {
	c := Chunk{Text: strings.Repeat("word ", 5000)}
	if got := len(c.Windows(0, 0)); got != 1 {
		t.Fatalf("got %d windows", got)
	}
}

func TestOversizedWordStillTerminates(t *testing.T) {
	c := Chunk{Text: strings.Repeat("a", 4000) + " tail"}
	ws := c.Windows(16, 4)
	if len(ws) < 2 || !strings.HasSuffix(ws[len(ws)-1], "tail") {
		t.Fatalf("got %d windows", len(ws))
	}
}

func TestLongParagraphStaysOneChunkWithSeveralWindows(t *testing.T) {
	doc, err := Parse([]byte("# H\n\n" + strings.Repeat("lorem ipsum dolor sit amet ", 200) + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Chunks) != 1 {
		t.Fatalf("want 1 chunk, got %d", len(doc.Chunks))
	}
	if n := len(doc.Chunks[0].Windows(128, 16)); n < 2 {
		t.Fatalf("want several windows, got %d", n)
	}
}
