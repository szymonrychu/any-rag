package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/markdown"
)

var blockRE = regexp.MustCompile(`<div class="blk( hl)?" data-l1="(\d+)" data-l2="(\d+)"( id="hit")?>`)

type renderedBlock struct {
	l1, l2  int
	hl, hit bool
}

func blocksOf(t *testing.T, html string) []renderedBlock {
	t.Helper()
	var out []renderedBlock
	for _, m := range blockRE.FindAllStringSubmatch(html, -1) {
		l1, _ := strconv.Atoi(m[2])
		l2, _ := strconv.Atoi(m[3])
		out = append(out, renderedBlock{l1, l2, m[1] != "", m[4] != ""})
	}
	return out
}

func TestRenderTableAlignsWithoutStyle(t *testing.T) {
	out := string(renderMarkdown("| a | b |\n|:--|--:|\n| 1 | 2 |\n", 0, -1))
	for _, want := range []string{"<table>", `align="left"`, `align="right"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if strings.Contains(out, "style=") {
		t.Errorf("style attribute in %s", out)
	}
}

func TestRenderGFM(t *testing.T) {
	out := string(renderMarkdown("~~gone~~ and https://example.com/x\n\n- [x] done\n- [ ] todo\n", 0, -1))
	for _, want := range []string{"<del>gone</del>", `<a href="https://example.com/x">`, `type="checkbox"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func TestRenderDropsRawHTML(t *testing.T) {
	out := string(renderMarkdown("<script>alert(1)</script>\n\ntext <b onclick=x>bold</b> <img src=x onerror=y>\n", 0, -1))
	for _, bad := range []string{"<script", "<b ", "<img", "onerror", "onclick"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q survived in %s", bad, out)
		}
	}
}

func TestRenderEmptiesJavascriptLink(t *testing.T) {
	out := string(renderMarkdown("[x](javascript:alert(1))\n", 0, -1))
	if strings.Contains(out, "javascript:") || !strings.Contains(out, `href=""`) {
		t.Errorf("javascript link not emptied: %s", out)
	}
}

func TestRenderBlockLinesAndHit(t *testing.T) {
	src := "# Title\n\npara one\nstill one\n\n```go\nx := 1\n\ny := 2\n```\n\n- a\n- b\n\n---\n\nlast\n"
	want := [][2]int{{1, 1}, {3, 4}, {6, 10}, {12, 13}, {15, 15}, {17, 17}}
	got := blocksOf(t, string(renderMarkdown(src, 0, -1)))
	if len(got) != len(want) {
		t.Fatalf("blocks = %+v, want %d", got, len(want))
	}
	for i, w := range want {
		if got[i].l1 != w[0] || got[i].l2 != w[1] || got[i].hl || got[i].hit {
			t.Errorf("block %d = %+v, want lines %v and no highlight", i, got[i], w)
		}
	}
	// A range inside the code block, and one spanning two blocks.
	got = blocksOf(t, string(renderMarkdown(src, 8, 8)))
	for i, b := range got {
		if b.hl != (i == 2) || b.hit != (i == 2) {
			t.Errorf("range 8-8: block %d = %+v", i, b)
		}
	}
	got = blocksOf(t, string(renderMarkdown(src, 4, 12)))
	for i, b := range got {
		if b.hl != (i >= 1 && i <= 3) || b.hit != (i == 1) {
			t.Errorf("range 4-12: block %d = %+v", i, b)
		}
	}
}

func TestRenderCountsFrontMatterLines(t *testing.T) {
	src := "---\ntitle: T\n---\n# Intro\n\nBody text.\n"
	out := string(renderMarkdown(src, 6, 6))
	got := blocksOf(t, out)
	if len(got) != 2 || got[0].l1 != 4 || got[1].l1 != 6 || got[1].l2 != 6 || !got[1].hit || got[0].hl {
		t.Errorf("blocks = %+v", got)
	}
	if strings.Contains(out, "title: T") {
		t.Errorf("front matter rendered: %s", out)
	}
}

// The highlighted blocks must cover the lines of every chunk the chunker emits.
func TestRenderHighlightCoversChunkerRanges(t *testing.T) {
	files, err := filepath.Glob("../markdown/testdata/*.md")
	if err != nil || len(files) == 0 {
		t.Fatalf("no goldens: %v", err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := markdown.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range doc.Chunks {
			blocks := blocksOf(t, string(renderMarkdown(string(raw), c.StartLine, c.EndLine)))
			hits := 0
			for _, b := range blocks {
				overlaps := b.l1 <= c.EndLine && b.l2 >= c.StartLine
				if b.hl != overlaps {
					t.Errorf("%s chunk %d (lines %d-%d): block %+v hl mismatch", filepath.Base(f), c.Ordinal, c.StartLine, c.EndLine, b)
				}
				if b.hit {
					hits++
				}
			}
			if hits != 1 {
				t.Errorf("%s chunk %d: %d hit anchors", filepath.Base(f), c.Ordinal, hits)
			}
			for l := c.StartLine; l <= c.EndLine; l++ {
				covered := false
				for _, b := range blocks {
					covered = covered || (b.hl && b.l1 <= l && l <= b.l2)
				}
				if !covered {
					t.Errorf("%s chunk %d (lines %d-%d): line %d not in a highlighted block", filepath.Base(f), c.Ordinal, c.StartLine, c.EndLine, l)
				}
			}
		}
	}
}
