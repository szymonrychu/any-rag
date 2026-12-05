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
	want := hashes(t, base)
	if len(want) != 2 {
		t.Fatalf("want 2 chunks, got %d", len(want))
	}
	for _, tc := range []struct{ name, src string }{
		{"crlf", strings.ReplaceAll(base, "\n", "\r\n")},
		{"nfd", "# Cafe\u0301\n\nnai\u0308ve text\n\nsecond\n"},
		{"trailing", "# Café  \n\nnaïve text \t\n\nsecond\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := hashes(t, tc.src)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("hashes differ: %v vs %v", got, want)
			}
		})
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
	for _, tc := range []struct{ name, src, want string }{
		{"entity and escape", "# A &amp; B \\*x\\*\n\nbody\n", "A & B *x*"},
		{"entity only", "# &lt;tag&gt;\n\nbody\n", "<tag>"},
		{"setext", "A &amp; B\n===\n\nbody\n", "A & B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := Parse([]byte(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			if got := doc.Chunks[0].HeadingPath; got != tc.want {
				t.Errorf("HeadingPath = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNestedFencedCodeKeepsFencesInListItem(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"nested fence", "- b\n  ```\n  code\n  ```", "b\n  ```\n  code\n  ```"},
		{"fence first", "- ```\n  code\n  ```\n", "```\n  code\n  ```"},
		{"tilde with trailing item", "- b\n  ~~~go\n  x\n  ~~~\n- c\n", "b\n  ~~~go\n  x\n  ~~~"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := Parse([]byte(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			c := doc.Chunks[0]
			if c.Text != tc.want {
				t.Errorf("Text = %q, want %q", c.Text, tc.want)
			}
			if got := tc.src[c.StartByte:c.EndByte]; got != c.Text {
				t.Errorf("offsets slice %q != text %q", got, c.Text)
			}
		})
	}
}

func TestFrontMatterBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		fm        bool
		wantFirst string
		wantErr   bool
	}{
		{"mapping", "---\na: 1\n---\nbody\n", true, "body", false},
		{"empty", "---\n---\nbody\n", false, "body", false},
		{"blank only", "---\n\n---\nbody\n", false, "body", false},
		{"scalar", "---\nscalar\n---\nbody\n", false, "body", false},
		{"text between rules", "---\n\ntext\n---\nmore\n", false, "more", false},
		{"list", "---\n- a\n- b\n---\nbody\n", false, "a", false},
		{"malformed mapping", "---\n: : [\n---\ntext\n", false, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := Parse([]byte(tc.src))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if (doc.FrontMatter != nil) != tc.fm {
				t.Errorf("front matter = %v, want present=%v", doc.FrontMatter, tc.fm)
			}
			if len(doc.Chunks) == 0 || !strings.Contains(doc.Chunks[0].Text, tc.wantFirst) {
				t.Errorf("first chunk want %q, got %+v", tc.wantFirst, doc.Chunks)
			}
		})
	}
}

func TestNormalizeStripsLeadingBOM(t *testing.T) {
	if got := string(Normalize([]byte("\ufeff# H\n"))); got != "# H\n" {
		t.Errorf("Normalize = %q", got)
	}
	doc, err := Parse([]byte("\ufeff---\na: 1\n---\nbody\n"))
	if err != nil || doc.FrontMatter["a"] != 1 {
		t.Errorf("BOM before front matter: fm=%v err=%v", doc.FrontMatter, err)
	}
}

func TestQuoteContainersAreQuoteChunks(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"list in quote", "> - a\n> - b\n"},
		{"html in quote", "> <div>hi</div>\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := Parse([]byte(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			if len(doc.Chunks) == 0 {
				t.Fatal("no chunks")
			}
			for _, c := range doc.Chunks {
				if c.Kind != KindQuote {
					t.Errorf("kind = %q, want quote", c.Kind)
				}
			}
		})
	}
}

func TestContainerChunkSpansWholeLines(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"table in item", "- b\n  | a | b |\n  |---|---|\n  | 1 | 2 |", "b\n  | a | b |\n  |---|---|\n  | 1 | 2 |"},
		{"empty fence ends item", "1. one\n   ```\n   ```", "one\n   ```\n   ```"},
		{"empty fence then item", "1. one\n   ```\n   ```\n2. two\n", "one\n   ```\n   ```"},
		{"before thematic break", "- a\n---\n", "a"},
		{"quote blank line trimmed", "> - a\n>\n> text\n", "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := Parse([]byte(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			c := doc.Chunks[0]
			if c.Text != tc.want {
				t.Errorf("Text = %q, want %q", c.Text, tc.want)
			}
			if got := tc.src[c.StartByte:c.EndByte]; got != c.Text {
				t.Errorf("offsets slice %q != text %q", got, c.Text)
			}
		})
	}
}
