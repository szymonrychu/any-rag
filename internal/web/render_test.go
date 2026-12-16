package web

import (
	"errors"
	goast "go/ast"
	goparser "go/parser"
	gotoken "go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/yuin/goldmark/parser"

	"github.com/szymonrychu/any-rag/internal/markdown"
	"github.com/szymonrychu/any-rag/internal/rag"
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

func TestRenderBlockedAutolinkIsPlainText(t *testing.T) {
	for _, label := range []string{"javascript:alert(1)", "data:text/html,hi"} {
		out := string(renderMarkdown("<"+label+">\n", 0, -1))
		if strings.Contains(out, "href") || strings.Contains(out, "<a") {
			t.Errorf("%q still a link: %s", label, out)
		}
		if !strings.Contains(out, label) {
			t.Errorf("label %q missing from %s", label, out)
		}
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

func TestRenderFrontMatterOnlyDocumentHasNoBody(t *testing.T) {
	for _, src := range []string{"---\na: 1\n---", "---\na: 1\n---\n", "---\na: 1\n---\n\n"} {
		if out := string(renderMarkdown(src, 0, -1)); strings.TrimSpace(out) != "" {
			t.Errorf("%q rendered %q, want nothing", src, out)
		}
	}
	got := blocksOf(t, string(renderMarkdown("---\na: 1\n---\nbody", 4, 4)))
	if len(got) != 1 || got[0].l1 != 4 || !got[0].hl {
		t.Errorf("blocks after front matter = %+v", got)
	}
}

func TestRenderPassageKeepsFrontMatterLookingLines(t *testing.T) {
	text := "---\nkey: value\n---"
	if out := string(renderPassage(rag.Chunk{Kind: rag.KindParagraph, Text: text}, "", "")); !strings.Contains(out, "key: value") {
		t.Errorf("passage lost its first lines: %s", out)
	}
	if out := string(renderMarkdown(text+"\nbody\n", 0, -1)); strings.Contains(out, "key: value") {
		t.Errorf("document front matter rendered: %s", out)
	}
}

func TestRenderPassageShowsCodeEscapedAndMarked(t *testing.T) {
	c := rag.Chunk{Kind: rag.KindCode, Lang: "go", Text: "# not a heading\nx := \"<b>\" // Needle"}
	out := string(renderPassage(c, "needle", ""))
	for _, want := range []string{`<pre><code class="language-go">`, "# not a heading", "&lt;b&gt;", "<mark>Needle</mark>"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if strings.Contains(out, "<h1") || strings.Contains(out, "<b>") {
		t.Errorf("code was rendered as markup: %s", out)
	}
	if out := string(renderPassage(rag.Chunk{Kind: rag.KindCode, Text: "x"}, "", "")); !strings.Contains(out, "<pre><code>x</code></pre>") {
		t.Errorf("code without a language = %s", out)
	}
}

func TestRenderPassageListItemIsAListNotCode(t *testing.T) {
	// The stored text of "10. needle item" plus a continuation line: the marker
	// is gone and the continuation keeps its four spaces.
	c := rag.Chunk{Kind: rag.KindListItem, Text: "needle item\n    more text"}
	out := string(renderPassage(c, "needle", ""))
	if !strings.Contains(out, "<li><mark>needle</mark> item") || !strings.Contains(out, "more text") || strings.Contains(out, "<pre") {
		t.Errorf("list item passage = %s", out)
	}
}

func TestRenderPassageMarksTextNotMarkup(t *testing.T) {
	out := string(renderPassage(rag.Chunk{Kind: rag.KindParagraph, Text: "see [example](http://example.com/x) & more", StartLine: 1, EndLine: 1}, "example amp", "see [example](http://example.com/x) & more\n"))
	for _, want := range []string{`<a href="http://example.com/x"><mark>example</mark></a>`, "&amp; more"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if strings.Contains(out, "<mark>amp") {
		t.Errorf("an entity was marked: %s", out)
	}
}

func TestRenderFallsBackToEscapedSourceWhenConvertFails(t *testing.T) {
	failing := func([]byte, io.Writer, ...parser.ParseOption) error { return errors.New("boom") }
	out := string(convertMarkdown(failing, []byte("<b>x</b> & y\n"), hitRange{hi: -1}))
	if out != "<pre>&lt;b&gt;x&lt;/b&gt; &amp; y\n</pre>\n" {
		t.Errorf("fallback = %q", out)
	}
}

var unsafeURLRE = regexp.MustCompile(`(?i)(href|src)="[^"]*(javascript|vbscript|data|file):`)

func TestRenderEmptiesDangerousURLs(t *testing.T) {
	for _, src := range []string{
		"[x](data:text/html,hi)",
		"![i](data:image/png;base64,AAAA)",
		"![i](DATA:image/gif;base64,AAAA)",
		"<data:text/html,hi>",
		"<javascript:alert(1)>",
		"![](javascript:alert(1))",
		"[x](javascript&#58;alert(1))",
		"[x](JaVa&#x73;cript:alert(1))",
		"[x](data&colon;text/html,hi)",
		"[x](<java&#9;script:alert(1)>)",
		"[x][r]\n\n[r]: javascript:alert(1)",
		"[x](vbscript:msgbox(1))",
		"[x](VBScript:msgbox(1))",
		"[x](file:///etc/passwd)",
		"[x](FILE:///etc/passwd)",
		"![i](file:///etc/passwd)",
		"![i](VbScript:x)",
		"<vbscript:msgbox(1)>",
		"<file:///etc/passwd>",
		"[x](fi&#10;le:///etc/passwd)",
	} {
		out := string(renderMarkdown(src+"\n", 0, -1))
		if unsafeURLRE.MatchString(out) {
			t.Errorf("%q: dangerous URL survived in %s", src, out)
		}
	}
	// A normal link and image are kept.
	out := string(renderMarkdown("[x](https://example.com/a) ![i](/img.png)\n", 0, -1))
	if !strings.Contains(out, `href="https://example.com/a"`) || !strings.Contains(out, `src="/img.png"`) {
		t.Errorf("safe URLs were emptied: %s", out)
	}
}

// Link reference definitions belong to no block: a range on them highlights
// nothing, a range reaching the next block highlights that block.
func TestRenderHighlightWithLeadingLinkDefinitions(t *testing.T) {
	src := "[a]: https://example.com\n\n# Title\n\ntext [a]\n"
	got := blocksOf(t, string(renderMarkdown(src, 1, 1)))
	if len(got) != 2 || got[0].l1 != 3 || got[0].hl || got[1].hl {
		t.Errorf("range on the definition: blocks = %+v", got)
	}
	got = blocksOf(t, string(renderMarkdown(src, 1, 3)))
	if len(got) != 2 || !got[0].hl || !got[0].hit || got[1].hl {
		t.Errorf("range 1-3: blocks = %+v", got)
	}
	got = blocksOf(t, string(renderMarkdown("one\n\n[a]: https://example.com\n\ntwo [a]\n", 1, 5)))
	if len(got) != 2 || got[0].l2 != 1 {
		t.Errorf("definition between paragraphs: blocks = %+v", got)
	}
}

func TestAsListItem(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"one", "- one"},
		{"one\n    two", "- one\n  two"},
		{"one\n  - a\n    - b", "- one\n  - a\n    - b"},
		{"one\n\n   para", "- one\n\n  para"},
		{"[ ] todo", "- [ ] todo"},
	} {
		if got := asListItem(c.in); got != c.want {
			t.Errorf("asListItem(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRenderPassageHasNoLineNumbers(t *testing.T) {
	c := rag.Chunk{Kind: rag.KindParagraph, StartLine: 2, EndLine: 3, Text: "one\ntwo"}
	out := string(renderPassage(c, "", "x\none\ntwo\n"))
	if strings.Contains(out, "data-l1") || strings.Contains(out, "blk") || !strings.Contains(out, "<p>one\ntwo</p>") {
		t.Errorf("passage = %s", out)
	}
}

func TestRenderBlockedImageShowsAltText(t *testing.T) {
	for _, src := range []string{"![the *alt* text](data:image/png;base64,AAAA)", "![the *alt* text](javascript:x)"} {
		out := string(renderMarkdown(src+"\n", 0, -1))
		if strings.Contains(out, "<img") || !strings.Contains(out, "the <em>alt</em> text") {
			t.Errorf("%q: blocked image = %s", src, out)
		}
	}
}

// The chunker stores a quoted table or list item as raw lines: the first line
// without its marker, the later lines as they are.
func TestRenderPassageQuotedTableAndItem(t *testing.T) {
	for _, c := range []struct {
		src  string
		kind rag.ChunkKind
		want []string
	}{
		{"> | a | b |\n> |---|---|\n> | 1 | 2 |\n", rag.KindTable, []string{"<blockquote>", "<table>", "<th>a</th>", "<td>2</td>"}},
		{"| a | b |\n|---|---|\n| 1 | 2 |\n", rag.KindTable, []string{"<table>", "<td>1</td>"}},
		{"> - one\n>   more\n> - two\n", rag.KindQuote, []string{"<blockquote>", "<ul>", "<li>one\nmore</li>"}},
	} {
		doc, err := markdown.Parse([]byte(c.src))
		if err != nil || len(doc.Chunks) == 0 {
			t.Fatalf("%q: chunks %v, err %v", c.src, doc, err)
		}
		ch := doc.Chunks[0]
		out := string(renderPassage(rag.Chunk{Kind: c.kind, Text: ch.Text}, "", ""))
		if ch.Kind != string(c.kind) {
			t.Errorf("%q: chunk kind = %s", c.src, ch.Kind)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%q (stored %q): missing %q in %s", c.src, ch.Text, w, out)
			}
		}
		if strings.Contains(out, "<p>|") {
			t.Errorf("%q: table rendered as a paragraph: %s", c.src, out)
		}
	}
}

// goldmark's own IsDangerousURL already empties plain javascript:, vbscript:,
// file: and data: links, so the render test alone cannot pin urlTransformer.
// These forms pass goldmark's check (an entity or a control character hides the
// scheme, or data:image/... is allowed) and are emptied only by urlTransformer.
func TestRenderEmptiesObfuscatedURLsExactly(t *testing.T) {
	for _, src := range []string{
		"[x](javascript&#58;alert(1))",
		"[x](JaVa&#x73;cript:alert(1))",
		"[x](data&colon;text/html,hi)",
		"[x](<java&#9;script:alert(1)>)",
		"[x](fi&#10;le:///etc/passwd)",
		"[x](data:image/png;base64,AAAA)",
	} {
		out := string(renderMarkdown(src+"\n", 0, -1))
		if !strings.Contains(out, `<a href="">x</a>`) {
			t.Errorf("%q: href not emptied in %s", src, out)
		}
	}
}

func TestBlockedURL(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"javascript:alert(1)", true},
		{"JaVaScRiPt:alert(1)", true},
		{"java\tscript:alert(1)", true},
		{"java\nscript:alert(1)", true},
		{"java\x00script:alert(1)", true},
		{"\x01javascript:alert(1)", true},
		{" javascript:alert(1)", true},
		{"javascript&#58;alert(1)", true},
		{"java&#9;script:alert(1)", true},
		{"JaVa&#x73;cript:alert(1)", true},
		{"javascript&colon;alert(1)", true},
		{"vbscript:msgbox(1)", true},
		{"VBScript:msgbox(1)", true},
		{"vb\tscript:x", true},
		{"file:///etc/passwd", true},
		{"FILE:///etc/passwd", true},
		{"fi&#10;le:///etc/passwd", true},
		{"fi\nle:///etc/passwd", true},
		{"data:text/html,hi", true},
		{"data:image/png;base64,AAAA", true},
		{"DATA:image/gif;base64,AAAA", true},
		{"da\\ta:text/html,hi", false}, // a backslash before a letter is not an escape
		{"https://example.com/a", false},
		{"http://example.com/?q=javascript:x", false},
		{"/docs/javascript:x", false},
		{"relative/path.md", false},
		{"./file:x", false},
		{"#frag", false},
		{"#javascript:x", false},
		{"mailto:a@example.com", false},
		{"", false},
	} {
		if got := blockedURL([]byte(c.in)); got != c.want {
			t.Errorf("blockedURL(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// The chunker stores a quoted or listed item without its first marker, so the
// passage is rebuilt from the document lines. Each shape keeps its number,
// quote depth and continuation, and no text is lost.
func TestRenderPassageFromSourceLines(t *testing.T) {
	for _, c := range []struct {
		name string
		src  string
		n    int // chunk index
		want []string
		not  []string
	}{
		{"ordered quoted item", "> 3. step\n> more\n", 0, []string{"<blockquote>", `<ol start="3">`, "<li>step\nmore</li>"}, []string{"<ul>"}},
		{"second ordered quoted item", "> 3. step\n> 4. next\n", 1, []string{`<ol start="4">`, "<li>next</li>"}, nil},
		{"single line quoted item", "> - one\n", 0, []string{"<blockquote>", "<ul>", "<li>one</li>"}, nil},
		{"lazy continuation", "> - one\nlazy\n", 0, []string{"<blockquote>", "<ul>", "<li>one\nlazy</li>"}, nil},
		{"lazy ordered continuation", "> 3. step\nlazy\n", 0, []string{`<ol start="3">`, "<li>step\nlazy</li>"}, nil},
		{"doubly quoted item", "> > - one\n> > more\n", 0, []string{"<blockquote>\n<blockquote>", "<ul>", "<li>one\nmore</li>"}, nil},
		{"doubly quoted single line", "> > - one\n", 0, []string{"<blockquote>\n<blockquote>", "<li>one</li>"}, nil},
		{"nested quoted item", "> - a\n>   - b\n", 0, []string{"<li>a\n<ul>", "<li>b</li>"}, nil},
		{"quoted paragraph in item", "> - one\n>\n>   para\n", 0, []string{"<li>\n<p>one</p>", "<p>para</p>"}, nil},
		{"ordered item", "10. a\n    more\n", 0, []string{`<ol start="10">`, "<li>a\nmore</li>"}, nil},
		{"item with code block", "- a\n\n      code\n", 0, []string{"<p>a</p>", "<pre><code>code\n</code></pre>"}, nil},
		{"wide item with code block", "10. a\n\n        code\n", 0, []string{"<pre><code>code\n</code></pre>"}, nil},
		{"nested list item", "- a\n  - b\n    more\n", 0, []string{"<li>a\n<ul>", "<li>b\nmore</li>"}, []string{"<pre"}},
		{"table", "| a | b |\n|---|---|\n| 1 | 2 |\n", 0, []string{"<table>", "<th>a</th>", "<td>2</td>"}, []string{"<p>|"}},
		{"quoted table", "> | a | b |\n> |---|---|\n> | 1 | 2 |\n", 0, []string{"<blockquote>", "<table>", "<td>1</td>"}, []string{"<p>|"}},
		{"plain multi-paragraph quote", "> one\n>\n> two\n", 1, []string{"<blockquote>", "<p>two</p>"}, nil},
		{"front matter shifts the lines", "---\ntitle: t\n---\n\n> 3. step\n> more\n", 0, []string{`<ol start="3">`, "<li>step\nmore</li>"}, []string{"title"}},
		{"indented top-level list", "   - a\n   - b\n", 0, []string{"<ul>", "<li>a</li>"}, []string{"<pre"}},
	} {
		doc, err := markdown.Parse([]byte(c.src))
		if err != nil || len(doc.Chunks) <= c.n {
			t.Fatalf("%s: chunks %+v, err %v", c.name, doc, err)
		}
		ch := doc.Chunks[c.n]
		out := string(renderPassage(rag.Chunk{Kind: rag.ChunkKind(ch.Kind), Text: ch.Text, StartLine: ch.StartLine, EndLine: ch.EndLine}, "", c.src))
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s (stored %q): missing %q in %s", c.name, ch.Text, w, out)
			}
		}
		for _, w := range c.not {
			if strings.Contains(out, w) {
				t.Errorf("%s (stored %q): unexpected %q in %s", c.name, ch.Text, w, out)
			}
		}
	}
}

// Without the document (or with changed content) the passage falls back to the
// stored text. A quoted item then shows as a bullet and loses its number, a
// single-line one or one with a lazy continuation shows no quote, and a doubly
// quoted one has its continuation outside the list item. The text stays.
func TestRenderPassageFallbackShapes(t *testing.T) {
	for _, c := range []struct {
		name, text string
		kind       rag.ChunkKind
		want       []string
	}{
		{"ordered quoted item", "step\n> more", rag.KindQuote, []string{"<ul>", "<li>step\nmore</li>"}},
		{"single line", "one", rag.KindQuote, []string{"<p>one</p>"}},
		{"lazy continuation", "one\nlazy", rag.KindQuote, []string{"<p>one\nlazy</p>"}},
		{"doubly quoted", "one\n> > more", rag.KindQuote, []string{"more"}},
	} {
		out := string(renderPassage(rag.Chunk{Kind: c.kind, Text: c.text, StartLine: 1, EndLine: 1}, "", "unrelated\n"))
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: missing %q in %s", c.name, w, out)
			}
		}
	}
}

// MEMORY.md rule: template.HTML is constructed only in trusted.
func TestTemplateHTMLOnlyInTrusted(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob: %v, %v", files, err)
	}
	fset := gotoken.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := goparser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, isFn := d.(*goast.FuncDecl)
			goast.Inspect(d, func(n goast.Node) bool {
				call, ok := n.(*goast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*goast.SelectorExpr)
				if !ok || sel.Sel.Name != "HTML" {
					return true
				}
				if x, ok := sel.X.(*goast.Ident); ok && x.Name == "template" && (!isFn || fn.Name.Name != "trusted") {
					t.Errorf("%s: template.HTML( outside trusted", fset.Position(call.Pos()))
				}
				return true
			})
		}
	}
}

// Merge joins small chunks of different kinds into one paragraph chunk whose
// stored text has no fences and no first list marker. The passage is rebuilt
// from the source lines, so code stays code and the bullets stay.
func TestRenderPassageOfMergedChunks(t *testing.T) {
	src := "# T\n\nShort intro.\n\n```sh\n# comment\nrun *args\nmake <target>\n```\n\n- one\n- two\n"
	doc, err := markdown.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	merged := markdown.Merge(doc.Chunks, markdown.DefaultMinTokens, markdown.DefaultMaxTokens)
	var ch markdown.Chunk
	for _, m := range merged {
		if strings.Contains(m.Text, "make <target>") {
			ch = m
		}
	}
	if ch.Kind != string(rag.KindParagraph) || !strings.Contains(ch.Text, "Short intro.") || !strings.Contains(ch.Text, "one") {
		t.Fatalf("chunks were not merged into one paragraph: %+v", merged)
	}
	out := string(renderPassage(rag.Chunk{Kind: rag.ChunkKind(ch.Kind), Text: ch.Text, StartLine: ch.StartLine, EndLine: ch.EndLine}, "", src))
	for _, w := range []string{"<p>Short intro.</p>", `<code class="language-sh"># comment` + "\n" + `run *args` + "\n" + `make &lt;target&gt;`, "<ul>", "<li>one</li>", "<li>two</li>"} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in %s", w, out)
		}
	}
	for _, w := range []string{"<h1", "<em>"} {
		if strings.Contains(out, w) {
			t.Errorf("unexpected %q in %s", w, out)
		}
	}
}

// chunkOf parses src, merges when asked, and returns the chunk holding want.
func chunkOf(t *testing.T, src, want string, merge bool) rag.Chunk {
	t.Helper()
	doc, err := markdown.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	chunks := doc.Chunks
	if merge {
		chunks = markdown.Merge(chunks, markdown.DefaultMinTokens, markdown.DefaultMaxTokens)
	}
	for _, m := range chunks {
		if strings.Contains(m.Text, want) {
			return rag.Chunk{Kind: rag.ChunkKind(m.Kind), Text: m.Text, StartLine: m.StartLine, EndLine: m.EndLine}
		}
	}
	t.Fatalf("no chunk with %q in %+v", want, chunks)
	return rag.Chunk{}
}

// The chunker stores an HTML block tag-stripped under the line range of the raw
// HTML, which goldmark drops. The passage must still show the stored text and
// the query mark: single, quoted and merged with other small chunks.
func TestRenderPassageOfHTMLBlockChunks(t *testing.T) {
	for _, c := range []struct {
		name, src string
		merge     bool
		want      []string
	}{
		{"single", "<div>Hello needle world</div>\n", false, []string{"Hello <mark>needle</mark> world"}},
		{"multi line", "<div>\nHello needle\n</div>\n", false, []string{"Hello <mark>needle</mark>"}},
		{"quoted", "> <div>needle</div>\n", false, []string{"<mark>needle</mark>"}},
		{"merged", "Intro words.\n\n<div>needle inside</div>\n\nOutro words.\n", true, []string{"Intro words.", "<mark>needle</mark> inside", "Outro words."}},
	} {
		ch := chunkOf(t, c.src, "needle", c.merge)
		out := string(renderPassage(ch, "needle", c.src))
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s (stored %q): missing %q in %s", c.name, ch.Text, w, out)
			}
		}
		if strings.Contains(out, "<div") {
			t.Errorf("%s: raw HTML in %s", c.name, out)
		}
	}
}

// A stale document must not pass the check on a short first line, and a merged
// paragraph whose document was edited falls back to the stored text.
func TestRenderPassageStaleMergedParagraph(t *testing.T) {
	src := "# T\n\nShort intro.\n\n```sh\n# comment\nmake <target>\n```\n\n- one\n"
	ch := chunkOf(t, src, "make <target>", true)
	if ch.Kind != rag.KindParagraph {
		t.Fatalf("not merged: %+v", ch)
	}
	if _, ok := passageLines(ch, src); !ok {
		t.Fatal("fresh content must give the lines")
	}
	edited := strings.Replace(src, "- one", "- changed", 1)
	if _, ok := passageLines(ch, edited); ok {
		t.Error("edited last line must be stale")
	}
	edited = strings.Replace(src, "Short intro.", "Other intro.", 1)
	if _, ok := passageLines(ch, edited); ok {
		t.Error("edited first line must be stale")
	}
	out := string(renderPassage(ch, "", edited))
	if !strings.Contains(out, "<pre>") || !strings.Contains(out, "make &lt;target&gt;") {
		t.Errorf("no escaped fallback: %s", out)
	}
}

func TestPassageLinesStalenessIsStrict(t *testing.T) {
	c := rag.Chunk{Kind: rag.KindParagraph, Text: "a", StartLine: 1, EndLine: 3}
	if _, ok := passageLines(c, "x\nbanana\nz\n"); ok {
		t.Error("a short stored line must not match inside another word")
	}
	if _, ok := passageLines(c, "x\ny\na\n"); !ok {
		t.Error("the line is at the end, so it matches")
	}
	c = rag.Chunk{Kind: rag.KindParagraph, Text: "\nfirst\nlast", StartLine: 1, EndLine: 3}
	if _, ok := passageLines(c, "gone\nvery\nmuch\n"); ok {
		t.Error("a stored text starting with an empty line must not match anything")
	}
	if _, ok := passageLines(rag.Chunk{Kind: rag.KindParagraph, Text: " \n", StartLine: 1, EndLine: 1}, "x\n"); ok {
		t.Error("a stored text without a non-empty line must report false")
	}
	if _, ok := passageLines(c, "first\nmid\nlast\n"); !ok {
		t.Error("leading empty stored line must be skipped")
	}
	// a closing fence may follow the last stored line
	c = rag.Chunk{Kind: rag.KindParagraph, Text: "intro\n\nrun it", StartLine: 1, EndLine: 5}
	if _, ok := passageLines(c, "intro\n\n```\nrun it\n```\n"); !ok {
		t.Error("closing fence after the last line must be allowed")
	}
	// the last stored line far from the end of the range is stale
	c = rag.Chunk{Kind: rag.KindParagraph, Text: "intro\nrun it", StartLine: 1, EndLine: 6}
	if _, ok := passageLines(c, "intro\nrun it\nq\nr\ns\nt\n"); ok {
		t.Error("last stored line not near the end must be stale")
	}
}

// Merged code has no fences: read as Markdown "# comment" is a heading, "*args"
// emphasis and "<target>" raw HTML. With the content stale or empty the
// paragraph is shown as escaped text instead.
func TestRenderPassageParagraphFallbackIsEscapedPre(t *testing.T) {
	text := "Short intro.\n\n# comment\nrun *args\nmake <target>\n\n- one"
	for _, content := range []string{"", "unrelated\n"} {
		out := string(renderPassage(rag.Chunk{Kind: rag.KindParagraph, Text: text, StartLine: 1, EndLine: 7}, "args", content))
		for _, w := range []string{"<pre>", "# comment", "run *<mark>args</mark>", "make &lt;target&gt;", "- one"} {
			if !strings.Contains(out, w) {
				t.Errorf("content %q: missing %q in %s", content, w, out)
			}
		}
		for _, w := range []string{"<h1", "<em>", "<ul>", "<target>"} {
			if strings.Contains(out, w) {
				t.Errorf("content %q: unexpected %q in %s", content, w, out)
			}
		}
	}
}

// A quote or list item whose Markdown fallback would still lose words shows the
// escaped stored text.
func TestRenderPassageItemFallbackLosingWordsIsEscapedPre(t *testing.T) {
	out := string(renderPassage(rag.Chunk{Kind: rag.KindListItem, Text: "<div>hidden</div>", StartLine: 1, EndLine: 1}, "", ""))
	if !strings.Contains(out, "<pre>&lt;div&gt;hidden&lt;/div&gt;</pre>") {
		t.Errorf("got %s", out)
	}
}

func TestHoldsText(t *testing.T) {
	for _, c := range []struct {
		name, html, stored string
		want               bool
	}{
		{"plain", "<p>one two</p>", "one two", true},
		{"emphasis", "<p><em>one</em> <strong>two</strong></p>", "*one* **two**", true},
		{"link", `<p><a href="https://example.com/z">text</a></p>`, "[text](https://example.com/z \"title\")", true},
		{"reference link", `<p><a href="/u">text</a></p>`, "[text][ref]\n\n[ref]: /u", true},
		{"image alt", `<p><img src="a.png" alt="the alt" /></p>`, "![the alt](a.png)", true},
		{"entity", "<p>a &amp; b</p>", "a &amp; b &copy;", true},
		{"autolink", `<p><a href="https://example.com">https://example.com</a></p>`, "<https://example.com>", true},
		{"inline html", "<p>a b</p>", "a <b>b</b>", true},
		{"no words", "", "---", true},
		{"checked task", `<ul><li><input checked="" disabled="" type="checkbox"> done</li></ul>`, "[x] done", true},
		{"upper task", `<ul><li><input checked="" disabled="" type="checkbox"> done</li></ul>`, "[X] done", true},
		{"open task", `<ul><li><input disabled="" type="checkbox"> todo</li></ul>`, "[ ] todo", true},
		{"nested quoted tasks", `<blockquote><ul><li><input checked="" disabled="" type="checkbox"> a</li><li><input disabled="" type="checkbox"> b</li></ul></blockquote>`, "> - [x] a\n> - [ ] b", true},
		{"numbered task", `<ol><li><input checked="" disabled="" type="checkbox"> a</li></ol>`, "1) [x] a", true},
		{"x word kept", "<p>a</p>", "[x] a\nsee [x] b", false},
		{"nested fence info", "<pre><code>run it\n</code></pre>", "  - ```sh\n    run it\n    ```", true},
		{"link with parens", `<p><a href="https://example.com/wiki/Foo_(bar)/baz">x</a> and <a href="https://example.com/wiki/Foo_(bar)">y</a></p>`, "[x](https://example.com/wiki/Foo_(bar)/baz) and [y](https://example.com/wiki/Foo_(bar))", true},
		{"dropped", "", "needle", false},
		{"dropped part", "<p>Intro</p>", "Intro\n\nneedle", false},
		{"dropped repeat", "<p>needle</p>", "needle\n\nneedle", false},
	} {
		if got := holdsText(c.html, c.stored); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

// A checked task item is stored as "[x] done"; the rendering shows a checkbox
// instead of the marker, so the passage must stay Markdown, not escaped text.
func TestRenderPassageCheckedTaskItem(t *testing.T) {
	src := "# T\n\n- [x] done\n- [ ] todo\n"
	ch := chunkOf(t, src, "[x] done", false)
	if ch.Kind != rag.KindListItem {
		t.Fatalf("not a list item: %+v", ch)
	}
	out := string(renderPassage(ch, "", src))
	if !strings.Contains(out, `type="checkbox"`) || !strings.Contains(out, "done") || strings.Contains(out, "<pre") {
		t.Errorf("list item passage = %s", out)
	}
}

func TestRenderPassageMergedParagraphWithCheckedTask(t *testing.T) {
	src := "# T\n\nShort intro.\n\n- [x] done\n- [ ] todo\n"
	ch := chunkOf(t, src, "Short intro.", true)
	if ch.Kind != rag.KindParagraph || !strings.Contains(ch.Text, "[x] done") {
		t.Fatalf("not merged: %+v", ch)
	}
	out := string(renderPassage(ch, "", src))
	if !strings.Contains(out, `type="checkbox"`) || !strings.Contains(out, "<p>Short intro.</p>") || strings.Contains(out, "<pre") {
		t.Errorf("merged passage = %s", out)
	}
}

// Accepted limit: the staleness check compares only the first and last stored
// lines, so an edit in the middle that only adds text to an item still renders.
func TestPassageLinesMidRangeAdditionIsNotStale(t *testing.T) {
	src := "# T\n\nShort intro.\n\n- one\n- two\n\nLast line.\n"
	ch := chunkOf(t, src, "Short intro.", true)
	if ch.Kind != rag.KindParagraph || !strings.Contains(ch.Text, "Last line.") {
		t.Fatalf("not merged: %+v", ch)
	}
	edited := strings.Replace(src, "- one", "- one and more words", 1)
	if _, ok := passageLines(ch, edited); !ok {
		t.Error("mid-range addition is accepted as fresh")
	}
}

// For every chunk of the chunker goldens, as parsed and as merged, whose lines
// are available, the rebuilt rendering must pass the visible-text check, so the
// fallback never replaces normal Markdown. HTML block chunks are the exception:
// their rendering is empty and that is what the check is for.
func TestRenderPassageRebuildHoldsTextOfGoldens(t *testing.T) {
	files, err := filepath.Glob("../markdown/testdata/*.md")
	if err != nil || len(files) == 0 {
		t.Fatalf("no goldens: %v", err)
	}
	htmlLine := regexp.MustCompile(`^[ >]*(-|\*|\d+\.)?[ >]*</?[A-Za-z!]`)
	checked := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := markdown.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, merge := range []bool{false, true} {
			chunks := doc.Chunks
			if merge {
				chunks = markdown.Merge(chunks, markdown.DefaultMinTokens, markdown.DefaultMaxTokens)
			}
			for _, m := range chunks {
				c := rag.Chunk{Kind: rag.ChunkKind(m.Kind), Text: m.Text, StartLine: m.StartLine, EndLine: m.EndLine}
				switch c.Kind {
				case rag.KindParagraph, rag.KindListItem, rag.KindTable, rag.KindQuote:
				default:
					continue
				}
				isHTML := false
				for _, l := range strings.Split(string(raw), "\n")[c.StartLine-1 : c.EndLine] {
					isHTML = isHTML || htmlLine.MatchString(l)
				}
				if isHTML {
					continue
				}
				lines, ok := passageLines(c, string(raw))
				if !ok {
					t.Errorf("%s chunk %d (%d-%d, merged %v): lines not found for %q", filepath.Base(f), m.Ordinal, c.StartLine, c.EndLine, merge, c.Text)
					continue
				}
				checked++
				h := convertMarkdown(mdRenderer.Convert, []byte(lines), hitRange{hi: -1, bare: true})
				if !holdsText(h, c.Text) {
					t.Errorf("%s chunk %d (merged %v): check fails for stored %q, rendered %s", filepath.Base(f), m.Ordinal, merge, c.Text, h)
				}
			}
		}
	}
	if checked < 20 {
		t.Errorf("only %d chunks checked", checked)
	}
}
