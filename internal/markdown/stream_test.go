package markdown

import (
	"fmt"
	"io"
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

func TestStreamPropagatesEmitError(t *testing.T) {
	want := io.ErrClosedPipe
	_, err := Stream(strings.NewReader(mixedDoc), StreamOptions{SectionBytes: 1}, func(Chunk) error { return want })
	if err != want {
		t.Fatalf("got %v", err)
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
	const limit = 64 << 20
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
		if count%2000 == 0 {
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
