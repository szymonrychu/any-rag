package markdown

import (
	"strings"
	"testing"
)

func TestShortChunkIsOneWindowOfEmbedText(t *testing.T) {
	c := Chunk{HeadingPath: "A > B", Text: "short text"}
	w := c.Windows(256, 32)
	if len(w) != 1 || w[0].Text != c.EmbedText() {
		t.Fatalf("got %+v", w)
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
		if EstimateTokens(w.Text) > limit {
			t.Errorf("window %d has %d tokens over limit %d", i, EstimateTokens(w.Text), limit)
		}
		if !strings.HasPrefix(w.Text, "Head\n\n") {
			t.Errorf("window %d lacks heading path", i)
		}
	}
	// overlap: about 16 tokens (48 bytes) of whole words repeat at the start of the next window
	for i, want := range []string{
		"wxxxxd we wxf wxxg wxxxh wxxxxi wj wxk wxxl",
		"wxxf wxxxg wxxxxh wi wxj wxxk wxxxl wxxxxm wn",
	} {
		if !strings.HasSuffix(ws[i].Text, " "+want) || !strings.HasPrefix(ws[i+1].Text, "Head\n\n"+want+" ") {
			t.Errorf("windows %d and %d do not overlap by %q:\n%q\n%q", i, i+1, want, ws[i].Text, ws[i+1].Text)
		}
	}
	last := strings.Fields(ws[len(ws)-1].Text)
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
	if len(ws) < 2 || !strings.HasSuffix(ws[len(ws)-1].Text, "tail") {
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

func TestLargeTableWindowsStayWithinBudget(t *testing.T) {
	row := "| alpha | beta | 12345 | gamma-delta |\n"
	text := strings.Repeat(row, 100*1024/len(row))
	ws := Chunk{Text: text}.Windows(8000-100, 8000/8)
	if len(ws) < 2 {
		t.Fatalf("want several windows, got %d", len(ws))
	}
	for i, w := range ws {
		if EstimateTokens(w.Text) > 8000-100 {
			t.Errorf("window %d has %d tokens over budget", i, EstimateTokens(w.Text))
		}
	}
}

func TestWindowsEndAtABlankLine(t *testing.T) {
	first := strings.Repeat("alpha ", 34) + "end"
	c := Chunk{HeadingPath: "Head", Text: first + "\n\n" + strings.Repeat("beta ", 100)}
	w := c.Windows(100, 10)[0]
	if c.Text[w.Start:w.End] != first || w.Text != "Head\n\n"+first {
		t.Fatalf("first window %+v", w)
	}
}
