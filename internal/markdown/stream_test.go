package markdown

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func streamAll(t *testing.T, src string, sectionBytes int) ([]Chunk, map[string]any) {
	t.Helper()
	var got []Chunk
	fm, err := Stream(strings.NewReader(src), StreamOptions{SectionBytes: sectionBytes}, func(c Chunk) error {
		got = append(got, c)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got, fm
}

const mixedDoc = "---\ntitle: T\n\ntags: [a]\n---\n# One\n\nintro para\n\n## Two\n\n- a\n\n  more a\n- b\n\n```go\nfunc x() {\n\n}\n```\n\n| h | i |\n|---|---|\n| 1 | 2 |\n\n# Three\r\n\r\nline  \r\nnext\n\n> quote\n>\n> again\n\n    indented\n\nfinal\n"

func TestStreamMatchesParseAtAnySectionSize(t *testing.T) {
	doc, err := Parse([]byte(mixedDoc))
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{1, 16, 64, 1 << 20} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			got, fm := streamAll(t, mixedDoc, size)
			if !reflect.DeepEqual(got, doc.Chunks) {
				t.Errorf("chunks differ\ngot:  %+v\nwant: %+v", got, doc.Chunks)
			}
			if !reflect.DeepEqual(fm, doc.FrontMatter) {
				t.Errorf("front matter %v want %v", fm, doc.FrontMatter)
			}
		})
	}
}

func TestStreamNeverSplitsFence(t *testing.T) {
	fence := "```\nfirst\n\n# not a heading\n\nplain after blank\n\nlast\n```"
	src := "# H\n\n" + fence + "\n\nafter\n"
	got, _ := streamAll(t, src, 1)
	var code []Chunk
	for _, c := range got {
		if c.Kind == KindCode {
			code = append(code, c)
		}
	}
	if len(code) != 1 || !strings.Contains(code[0].Text, "plain after blank") || !strings.Contains(code[0].Text, "last") {
		t.Fatalf("fence split: %+v", code)
	}
	if got[len(got)-1].HeadingPath != "H" {
		t.Errorf("heading not carried over: %+v", got[len(got)-1])
	}
}

var parityCases = []struct{ name, src string }{
	{"indented closer", "# A\n\n```\ncode\n    ```\n\nLetter line\n```\n\nafter\n"},
	{"quote marker inside fence", "# A\n\n```\ncode\n> ```\n\nLetter line\n```\n\nafter\n"},
	{"shorter closer", "# A\n\n````\ncode\n```\n\nLetter line\n````\n\nafter\n"},
	{"longer closer", "# A\n\n```\ncode\n`````\n\nafter\n"},
	{"mixed char closer", "# A\n\n```\ncode\n~~~\n\nLetter line\n```\n\nafter\n"},
	{"tilde fence", "# A\n\n~~~\ncode\n\nLetter line\n\n# h\n~~~\n\nafter\n"},
	{"tilde with backtick content", "# A\n\n~~~\ncode\n```\n\nLetter line\n~~~\n\nafter\n"},
	{"fence in quote", "# A\n\n> ```\n> code\n>\n> Letter line\n> ```\n\nafter\n"},
	{"quote fence closer too deep", "# A\n\n> ```\n> code\n> > ```\n>\n> Letter line\n> ```\n\nafter\n"},
	{"quote ends unclosed fence", "# A\n\n> ```\n> code\n\nLetter line\n\nafter\n"},
	{"fence in list", "# A\n\n- item\n\n  ```\n  code\n\n  Letter line\n  ```\n\nafter\n"},
	{"fence opened on list marker", "# A\n\n- ```\n  code\n\n  Letter line\n  ```\n\nafter\n"},
	{"ordered list fence", "# A\n\n10.  item\n\n    ```\n    code\n\n    Letter line\n    ```\n\nafter\n"},
	{"html pre with blank lines", "# A\n\n<pre>\nx\n\nLetter line\n\n# not heading\n</pre>\n\nafter\n"},
	{"html comment with blank lines", "# A\n\n<!--\nx\n\nLetter line\n\n# not heading\n-->\n\nafter\n"},
	{"html comment one line", "# A\n\n<!-- c -->\n\nafter\n"},
	{"html script upper case", "# A\n\n<SCRIPT>\nx\n\nLetter line\n</Script>\n\nafter\n"},
	{"html processing instruction", "# A\n\n<?php\nx\n\nLetter line\n?>\n\nafter\n"},
	{"html declaration", "# A\n\n<!DOCTYPE\nhtml\n\nLetter line\n>\n\nafter\n"},
	{"html cdata", "# A\n\n<![CDATA[\nx\n\nLetter line\n]]>\n\nafter\n"},
	{"type 7 closing tag then fence", "</textarea>\n```\n\n```\n\ntext after\n"},
	{"type 6 div holds comment start", "<div>\n<!--\n\n<textarea>\n-->\n\n### H3\n"},
	{"type 6 closing div holds fence and pi", "</div>\n````\n````\n<?php\n\n<pre>\n?>\n  \nplain 2\n"},
	{"front matter", mixedDoc},
}

func TestStreamParityOnContainerAndHTMLEdgeCases(t *testing.T) {
	for _, tc := range parityCases {
		for _, size := range []int{1, 8} {
			t.Run(fmt.Sprintf("%s/%d", tc.name, size), func(t *testing.T) {
				doc, err := Parse([]byte(tc.src))
				if err != nil {
					t.Fatal(err)
				}
				got, fm := streamAll(t, tc.src, size)
				if !reflect.DeepEqual(got, doc.Chunks) {
					t.Errorf("chunks differ\ngot:  %+v\nwant: %+v", got, doc.Chunks)
				}
				if !reflect.DeepEqual(fm, doc.FrontMatter) {
					t.Errorf("front matter %v want %v", fm, doc.FrontMatter)
				}
			})
		}
	}
}

// FuzzStreamParity checks that Stream at small section sizes equals Parse.
// Inputs with link reference definitions ("]:") are skipped: a definition
// resolves links only within its own section, which changes heading titles.
func FuzzStreamParity(f *testing.F) {
	for _, tc := range parityCases {
		f.Add(tc.src)
	}
	goldens, err := filepath.Glob("testdata/*.md")
	if err != nil {
		f.Fatal(err)
	}
	for _, g := range goldens {
		b, err := os.ReadFile(g)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(string(b))
	}
	f.Fuzz(func(t *testing.T, src string) {
		if strings.Contains(src, "]:") {
			t.Skip("link reference definitions are section-local")
		}
		doc, perr := Parse([]byte(src))
		for _, size := range []int{1, 8, 64} {
			var got []Chunk
			fm, err := Stream(strings.NewReader(src), StreamOptions{SectionBytes: size}, func(c Chunk) error {
				got = append(got, c)
				return nil
			})
			if (err != nil) != (perr != nil) {
				t.Fatalf("size %d: stream error %v, parse error %v", size, err, perr)
			}
			if perr != nil {
				continue
			}
			if !reflect.DeepEqual(got, doc.Chunks) {
				t.Fatalf("size %d: chunks differ\ngot:  %+v\nwant: %+v", size, got, doc.Chunks)
			}
			if !reflect.DeepEqual(fm, doc.FrontMatter) {
				t.Fatalf("size %d: front matter %v want %v", size, fm, doc.FrontMatter)
			}
		}
	})
}

func TestStreamPropagatesEmitError(t *testing.T) {
	want := io.ErrClosedPipe
	_, err := Stream(strings.NewReader(mixedDoc), StreamOptions{SectionBytes: 1}, func(Chunk) error { return want })
	if !errors.Is(err, want) {
		t.Fatalf("got %v", err)
	}
}

func TestStreamCutsAtBufferCap(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("# Big\n\n")
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&sb, "word%d\n", i)
	}
	sb.WriteString("\n\n- one\n- two\n\nlast para\n")
	var got []Chunk
	_, err := stream(strings.NewReader(sb.String()), StreamOptions{SectionBytes: 64}, 256, func(c Chunk) error {
		got = append(got, c)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, c := range got {
		all.WriteString(c.Text)
		all.WriteString(" ")
	}
	for _, w := range []string{"word0", "word100", "word199", "one", "two", "last para"} {
		if !strings.Contains(all.String(), w) {
			t.Errorf("text %q missing from output", w)
		}
	}
	paras := 0
	for _, c := range got {
		if strings.Contains(c.Text, "word0") || strings.Contains(c.Text, "word199") {
			paras++
		}
	}
	if paras < 2 {
		t.Errorf("long paragraph not cut at cap: %d chunks hold its ends", paras)
	}
}

// genReader generates a markdown document of about size bytes on the fly.
type genReader struct {
	left int
	n    int
	buf  []byte
}

func (g *genReader) Read(p []byte) (int, error) {
	for len(g.buf) == 0 {
		if g.left <= 0 {
			return 0, io.EOF
		}
		g.n++
		var sb strings.Builder
		if g.n%50 == 1 {
			fmt.Fprintf(&sb, "# Section %d\n\n", g.n)
		}
		fmt.Fprintf(&sb, "Paragraph %d %s\n\n", g.n, strings.Repeat("lorem ipsum dolor ", 40))
		if g.n%20 == 0 {
			sb.WriteString("```\ncode\n\nmore code\n```\n\n")
		}
		g.buf = []byte(sb.String())
		g.left -= len(g.buf)
	}
	n := copy(p, g.buf)
	g.buf = g.buf[n:]
	return n, nil
}

func TestStream100MBBoundedMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("100 MB stream skipped in -short mode")
	}
	const size = 100 << 20
	const limit = 32 << 20
	var ms runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms)
	base := ms.HeapAlloc
	var peak uint64
	count, bytes := 0, 0
	start := time.Now()
	_, err := Stream(&genReader{left: size}, StreamOptions{}, func(c Chunk) error {
		count++
		bytes += len(c.Text)
		if count%500 == 0 {
			runtime.ReadMemStats(&ms)
			peak = max(peak, ms.HeapAlloc)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if bytes < size/2 {
		t.Fatalf("only %d bytes of chunk text from %d", bytes, size)
	}
	if peak > base+limit {
		t.Errorf("peak heap %d MiB over baseline exceeds %d MiB", (peak-base)>>20, limit>>20)
	}
	t.Logf("%d chunks in %v, peak heap over baseline %d MiB", count, time.Since(start), (peak-base)>>20)
}
