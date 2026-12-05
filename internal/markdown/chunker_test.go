package markdown

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

type golden struct {
	FrontMatter map[string]any `json:"front_matter,omitempty"`
	Chunks      []Chunk        `json:"chunks"`
}

func TestParseGolden(t *testing.T) {
	inputs, err := filepath.Glob("testdata/*.md")
	if err != nil || len(inputs) == 0 {
		t.Fatalf("no inputs: %v", err)
	}
	for _, in := range inputs {
		name := strings.TrimSuffix(filepath.Base(in), ".md")
		t.Run(name, func(t *testing.T) {
			src, err := os.ReadFile(in)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := Parse(src)
			if err != nil {
				t.Fatal(err)
			}
			got, err := json.MarshalIndent(golden{doc.FrontMatter, doc.Chunks}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			path := strings.TrimSuffix(in, ".md") + ".golden.json"
			if *update {
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Errorf("golden mismatch for %s\ngot:\n%s\nwant:\n%s", name, got, want)
			}
		})
	}
}

func hashes(t *testing.T, src string) []string {
	t.Helper()
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range doc.Chunks {
		out = append(out, c.Hash)
	}
	return out
}

func TestHashesIgnoreLineEndingsUnicodeFormAndTrailingSpace(t *testing.T) {
	base := "# Café\n\nnaïve text\n\nsecond\n"
	variants := map[string]string{
		"crlf":     strings.ReplaceAll(base, "\n", "\r\n"),
		"nfd":      "# Cafe\u0301\n\nnai\u0308ve text\n\nsecond\n",
		"trailing": "# Café  \n\nnaïve text \t\n\nsecond\n",
	}
	want := hashes(t, base)
	if len(want) != 2 {
		t.Fatalf("want 2 chunks, got %d", len(want))
	}
	for name, v := range variants {
		got := hashes(t, v)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: hashes differ: %v vs %v", name, got, want)
		}
	}
}

func TestHeadingPathIsPartOfHash(t *testing.T) {
	a := hashes(t, "# A\n\nsame text\n")
	b := hashes(t, "# B\n\nsame text\n")
	if a[0] == b[0] {
		t.Error("renaming the heading must change the chunk hash")
	}
}

func TestEmbedTextPrependsHeadingPath(t *testing.T) {
	doc, err := Parse([]byte("# A\n\n## B\n\nbody\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := doc.Chunks[0].EmbedText(), "A > B\n\nbody"; got != want {
		t.Errorf("EmbedText = %q, want %q", got, want)
	}
}

func TestOffsetsPointAtChunkTextInNormalisedSource(t *testing.T) {
	src := "---\na: 1\n---\n# H\r\n\r\npara one\r\n\r\n- item\r\n  - sub\r\n"
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	norm := string(Normalize([]byte(src)))
	for _, c := range doc.Chunks {
		if got := norm[c.StartByte:c.EndByte]; got != c.Text {
			t.Errorf("chunk %d: source slice %q != text %q", c.Ordinal, got, c.Text)
		}
		if line := strings.Count(norm[:c.StartByte], "\n") + 1; line != c.StartLine {
			t.Errorf("chunk %d: start line %d, want %d", c.Ordinal, c.StartLine, line)
		}
	}
}

func TestInvalidFrontMatterIsAnError(t *testing.T) {
	if _, err := Parse([]byte("---\n: : [\n---\ntext\n")); err == nil {
		t.Error("want error for malformed front matter")
	}
}

func TestUnterminatedFrontMatterIsBody(t *testing.T) {
	doc, err := Parse([]byte("---\na: 1\n\ntext\n"))
	if err != nil {
		t.Fatal(err)
	}
	if doc.FrontMatter != nil {
		t.Errorf("front matter = %v, want none", doc.FrontMatter)
	}
	if len(doc.Chunks) == 0 || !strings.Contains(doc.Chunks[len(doc.Chunks)-1].Text, "text") {
		t.Errorf("unterminated fence must be parsed as body, got %+v", doc.Chunks)
	}
}

func TestHeadingTextResolvesEntitiesAndEscapes(t *testing.T) {
	doc, err := Parse([]byte("# A &amp; B \\*x\\*\n\nbody\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := doc.Chunks[0].HeadingPath, "A & B *x*"; got != want {
		t.Errorf("HeadingPath = %q, want %q", got, want)
	}
}
