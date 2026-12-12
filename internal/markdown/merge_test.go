package markdown

import (
	"cmp"
	"strings"
	"testing"
)

func words(n int) string { return strings.TrimSpace(strings.Repeat("word ", n)) }

func mergedOf(t *testing.T, src string, minTokens, maxTokens int) ([]Chunk, []Chunk) {
	t.Helper()
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return doc.Chunks, Merge(doc.Chunks, minTokens, maxTokens)
}

func TestMergeGroups(t *testing.T) {
	long := words(60) // 299 bytes, 100 estimated tokens
	for _, tc := range []struct {
		name   string
		src    string
		groups []int // parts per merged chunk, in order
		min    int   // minTokens; 0 means 64
	}{
		{"short paragraphs join", "# A\n\none\n\ntwo\n\nthree\n", []int{3}, 0},
		{"heading ends a group", "# A\n\none\n\n## B\n\ntwo\n", []int{1, 1}, 0},
		{"repeated heading title still ends a group", "# A\n\none\n\n# A\n\ntwo\n", []int{1, 1}, 0},
		{"two long chunks stay apart", "# A\n\n" + long + "\n\n" + long + "\n", []int{1, 1}, 0},
		{"short tail joins a long chunk", "# A\n\n" + long + "\n\ntail\n", []int{2}, 0},
		{"short head joins a long chunk", "# A\n\nhead\n\n" + long + "\n", []int{2}, 0},
		{"cap stops a group", "# A\n\n" + long + "\n\n" + long + "\n\n" + long + "\n\nx\n", []int{2, 2}, 200},
		{"list items join", "# A\n\n- one\n- two\n- three\n", []int{3}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parts, got := mergedOf(t, tc.src, cmp.Or(tc.min, 64), 256)
			if len(got) != len(tc.groups) {
				t.Fatalf("got %d chunks, want %d: %+v", len(got), len(tc.groups), got)
			}
			i := 0
			for g, n := range tc.groups {
				first, last := parts[i], parts[i+n-1]
				c := got[g]
				if c.Ordinal != g || c.StartLine != first.StartLine || c.EndLine != last.EndLine ||
					c.StartByte != first.StartByte || c.EndByte != last.EndByte || c.HeadingPath != first.HeadingPath {
					t.Errorf("chunk %d = %+v, want ordinal %d and range %d-%d (bytes %d-%d)", g, c, g, first.StartLine, last.EndLine, first.StartByte, last.EndByte)
				}
				var texts []string
				for _, p := range parts[i : i+n] {
					texts = append(texts, p.Text)
				}
				if want := strings.Join(texts, "\n\n"); c.Text != want {
					t.Errorf("chunk %d text = %q, want %q", g, c.Text, want)
				}
				if c.Hash != hashOf(c) {
					t.Errorf("chunk %d hash is not the hash of its embed text", g)
				}
				i += n
			}
		})
	}
}

func TestMergeKindAndLang(t *testing.T) {
	for _, tc := range []struct {
		name, src, kind, lang string
	}{
		{"same kind kept", "# A\n\n- one\n- two\n", KindListItem, ""},
		{"mixed kinds are paragraph", "# A\n\nRun:\n\n```sh\nmake\n```\n", KindParagraph, ""},
		{"same lang kept", "# A\n\n```go\na()\n```\n\n```go\nb()\n```\n", KindCode, "go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, got := mergedOf(t, tc.src, 64, 256)
			if len(got) != 1 || got[0].Kind != tc.kind || got[0].Lang != tc.lang {
				t.Errorf("got %+v, want one %s chunk with lang %q", got, tc.kind, tc.lang)
			}
		})
	}
}

func TestMergeDisabled(t *testing.T) {
	parts, got := mergedOf(t, "# A\n\none\n\ntwo\n", 0, 256)
	if len(got) != len(parts) {
		t.Errorf("minTokens 0 merged %d chunks into %d", len(parts), len(got))
	}
}
