package web

import (
	"bytes"
	"html"
	"html/template"
	"io"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/szymonrychu/any-rag/internal/markdown"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// blockKind is the wrapper the renderer puts around every top-level block. A
// wrapper, not attributes on the block itself, because goldmark's code block
// renderers ignore block attributes.
var blockKind = ast.NewNodeKind("RenderedBlock")

type blockNode struct {
	ast.BaseBlock
	l1, l2 int // 1-based source lines, as the chunker counts them
	hl     bool
	first  bool // the first highlighted block: the #hit anchor
}

func (*blockNode) Kind() ast.NodeKind { return blockKind }

func (n *blockNode) Dump(src []byte, level int) { ast.DumpHelper(n, src, level, nil, nil) }

// hitKey carries the matched line range of one render into the transformer.
var hitKey = parser.NewContextKey()

type hitRange struct {
	lo, hi, offset int
	bare           bool // no block wrappers: a passage is not a document, its lines are not document lines
}

type blockTransformer struct{}

type blockRenderer struct{}

func (blockRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(blockKind, func(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			_, _ = w.WriteString("</div>\n")
			return ast.WalkContinue, nil
		}
		b := n.(*blockNode)
		_, _ = w.WriteString(`<div class="blk`)
		if b.hl {
			_, _ = w.WriteString(` hl`)
		}
		_, _ = w.WriteString(`" data-l1="` + strconv.Itoa(b.l1) + `" data-l2="` + strconv.Itoa(b.l2) + `"`)
		if b.first {
			_, _ = w.WriteString(` id="hit"`)
		}
		_, _ = w.WriteString(">")
		return ast.WalkContinue, nil
	})
}

var mdRenderer = goldmark.New(
	goldmark.WithExtensions(
		// GFM, composed: extension.GFM takes no options and the default
		// cell alignment is a style attribute, which the CSP forbids.
		extension.NewTable(extension.WithTableCellAlignMethod(extension.TableCellAlignAttribute)),
		extension.Strikethrough,
		extension.Linkify,
		extension.TaskList,
	),
	goldmark.WithParserOptions(parser.WithASTTransformers(
		util.Prioritized(blockTransformer{}, 100),
		util.Prioritized(urlTransformer{}, 200),
	)),
	goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(blockRenderer{}, 100))),
	// No html.WithUnsafe: raw HTML is dropped and dangerous URLs are blocked.
)

// trusted is the only place the UI constructs template.HTML. Its callers pass
// goldmark output (no WithUnsafe: raw HTML dropped, dangerous URLs blocked by
// urlTransformer), or text escaped by html.EscapeString or markText, with
// <mark> added only to escaped text by markHTML.
func trusted(s string) template.HTML {
	return template.HTML(s) //nolint:gosec // see above
}

// renderMarkdown renders stored markdown to HTML. Each top-level block is wrapped in a div carrying
// its source lines (data-l1, data-l2) numbered as the chunker numbers them,
// front matter lines included. Blocks overlapping lines lo to hi (1-based,
// inclusive; hi < lo means none) get class hl and the first of them id hit.
// Front matter is not rendered: the page shows it in its own panel.
func renderMarkdown(content string, lo, hi int) template.HTML {
	norm := markdown.Normalize([]byte(content))
	fmLen := markdown.FrontMatterLen(norm)
	fmLines := bytes.Count(norm[:fmLen], []byte("\n"))
	if fmLen > 0 && norm[fmLen-1] != '\n' {
		fmLines++ // the closing fence ends the text without a newline
	}
	// Render the text with only its line endings normalised: Normalize also
	// trims trailing spaces, which would lose hard line breaks. The line
	// numbers are the same either way.
	body := []byte(strings.ReplaceAll(strings.ReplaceAll(strings.TrimPrefix(content, "\ufeff"), "\r\n", "\n"), "\r", "\n"))
	for range fmLines {
		i := bytes.IndexByte(body, '\n')
		if i < 0 {
			body = nil
			break
		}
		body = body[i+1:]
	}
	return trusted(convertMarkdown(mdRenderer.Convert, body, hitRange{lo: lo, hi: hi, offset: fmLines}))
}

// converter is goldmark's Convert, a parameter so the failure path is testable.
type converter func(src []byte, w io.Writer, opts ...parser.ParseOption) error

// convertMarkdown runs conv over body. When it fails the source is shown in an
// escaped pre block, so content is never silently hidden.
func convertMarkdown(conv converter, body []byte, hr hitRange) string {
	pc := parser.NewContext()
	pc.Set(hitKey, hr)
	var buf bytes.Buffer
	if err := conv(body, &buf, parser.WithContext(pc)); err != nil {
		slog.Warn("markdown render failed", "error", err)
		return "<pre>" + html.EscapeString(string(body)) + "</pre>\n"
	}
	return buf.String()
}

// renderPassage renders the text of one chunk, with the words of query marked.
// Chunk text is not a whole document: it has no front matter, and the chunker
// stores code without its fences and a list item or quote without its first
// marker, so the kind decides how it is shown. Code is an escaped pre block.
// A paragraph chunk may be several small chunks of other kinds merged (code,
// list items), so it is rebuilt from the source lines like a list item, table
// or quote: those lines in content (passageLines) keep the fences, the bullet,
// the number and the quote depth. When they are not available a list item
// gets a bullet back (asListItem) and a quoted table or item gets its quote
// back (asQuoted). The rest is Markdown.
// The blocks carry no line numbers: they would count from the chunk, not from
// the document.
func renderPassage(c rag.Chunk, query, content string) template.HTML {
	if c.Kind == rag.KindCode {
		var sb strings.Builder
		sb.WriteString("<pre><code")
		if c.Lang != "" {
			sb.WriteString(` class="language-` + html.EscapeString(string(c.Lang)) + `"`)
		}
		marked, _ := markText(c.Text, query)
		sb.WriteString(">" + marked + "</code></pre>\n")
		return trusted(sb.String())
	}
	src := c.Text
	switch c.Kind {
	case rag.KindParagraph, rag.KindListItem, rag.KindTable, rag.KindQuote:
		if lines, ok := passageLines(c, content); ok {
			src = lines
		} else if c.Kind == rag.KindListItem {
			src = asListItem(src)
		} else if c.Kind != rag.KindParagraph {
			src = asQuoted(src, c.Kind == rag.KindQuote)
		}
	}
	h := convertMarkdown(mdRenderer.Convert, []byte(src), hitRange{hi: -1, bare: true})
	return trusted(markHTML(h, query))
}

// passageLines returns the source lines of a chunk (StartLine to EndLine of
// the document, numbered as the chunker numbers them) with their common indent
// removed, so a nested item is not read as an indented code block. It reports
// false when the lines do not hold the chunk text, for instance when the
// content has changed since the chunk was stored.
func passageLines(c rag.Chunk, content string) (string, bool) {
	all := strings.Split(strings.ReplaceAll(strings.ReplaceAll(strings.TrimPrefix(content, "\ufeff"), "\r\n", "\n"), "\r", "\n"), "\n")
	if c.StartLine < 1 || c.EndLine < c.StartLine || c.EndLine > len(all) {
		return "", false
	}
	lines := all[c.StartLine-1 : c.EndLine]
	first, _, _ := strings.Cut(c.Text, "\n")
	first = strings.TrimSpace(first)
	if c.Kind == rag.KindParagraph {
		// A merged chunk can start with code, whose first source line is
		// its fence, so look for the stored first line in the whole range.
		if !strings.Contains(strings.Join(lines, "\n"), first) {
			return "", false
		}
	} else if !strings.Contains(lines[0], first) {
		return "", false
	}
	indent := -1
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if n := len(l) - len(strings.TrimLeft(l, " ")); indent < 0 || n < indent {
			indent = n
		}
	}
	var sb strings.Builder
	for i, l := range lines {
		if i > 0 {
			sb.WriteByte('\n')
		}
		if strings.TrimSpace(l) != "" {
			sb.WriteString(l[indent:])
		}
	}
	return sb.String(), true
}

// asQuoted restores the marker of a quoted table or list item when the source
// lines are not available. The chunker stores such a chunk as raw lines: the
// first line has its "> " (and for a list item its bullet) cut off, the later
// lines keep their "> ". The number of an ordered item and a quote depth above
// one cannot be recovered from the stored text; a chunk whose later lines are
// not quoted is left as it is.
func asQuoted(text string, item bool) string {
	first, rest, ok := strings.Cut(text, "\n")
	if !ok || !strings.HasPrefix(strings.TrimLeft(rest, " \t"), ">") {
		return text
	}
	if item {
		return "> - " + first + "\n" + rest
	}
	return "> " + first + "\n" + rest
}

// asListItem turns the stored text of a list item (its marker is cut off, the
// continuation lines keep their original indentation) back into a one-item
// bullet list. The continuation lines are dedented to their common indent and
// then indented to the item content, so a wide marker such as "10. " cannot
// turn them into an indented code block.
func asListItem(text string) string {
	lines := strings.Split(text, "\n")
	indent := -1
	for _, l := range lines[1:] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if n := len(l) - len(strings.TrimLeft(l, " \t")); indent < 0 || n < indent {
			indent = n
		}
	}
	var sb strings.Builder
	sb.WriteString("- " + lines[0])
	for _, l := range lines[1:] {
		sb.WriteByte('\n')
		if strings.TrimSpace(l) != "" {
			sb.WriteString("  " + l[indent:])
		}
	}
	return sb.String()
}

// markText escapes text and wraps the matches of the query words in mark. It
// reports whether anything matched. The words are split and matched as in the
// search snippets (highlight).
func markText(text, query string) (string, bool) {
	var sb strings.Builder
	found := false
	for _, s := range highlight(text, query) {
		if s.Match {
			found = true
			sb.WriteString("<mark>" + html.EscapeString(s.Text) + "</mark>")
		} else {
			sb.WriteString(html.EscapeString(s.Text))
		}
	}
	return sb.String(), found
}

// markHTML marks the query words in the text runs of rendered HTML, never in
// tags or attributes. A run is unescaped to match, so an entity cannot be
// split by a match, and escaped again; runs without a match are kept as they
// are.
func markHTML(h, query string) string {
	var out strings.Builder
	for len(h) > 0 {
		i := strings.IndexByte(h, '<')
		if i != 0 { // a text run
			if i < 0 {
				i = len(h)
			}
			if marked, ok := markText(html.UnescapeString(h[:i]), query); ok {
				out.WriteString(marked)
			} else {
				out.WriteString(h[:i])
			}
			h = h[i:]
			continue
		}
		end := strings.IndexByte(h, '>') // a tag: goldmark escapes any > inside it
		if end < 0 {
			end = len(h) - 1
		}
		out.WriteString(h[:end+1])
		h = h[end+1:]
	}
	return out.String()
}

// urlTransformer empties the destination of links whose scheme can run script
// or carry a payload. goldmark's own check lets data:image/... through, and it
// looks at the destination before entities are resolved. An autolink with such
// a scheme becomes plain text and an image becomes its alt text.
type urlTransformer struct{}

func (urlTransformer) Transform(doc *ast.Document, reader text.Reader, _ parser.Context) {
	var autos []*ast.AutoLink
	var imgs []*ast.Image
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := n.(type) {
		case *ast.Link:
			if blockedURL(v.Destination) {
				v.Destination = nil
			}
		case *ast.Image:
			if blockedURL(v.Destination) {
				imgs = append(imgs, v)
			}
		case *ast.AutoLink:
			if blockedURL(v.URL(reader.Source())) {
				autos = append(autos, v)
			}
		}
		return ast.WalkContinue, nil
	})
	for _, img := range imgs { // no img element: its alt text takes its place
		parent := img.Parent()
		for c := img.FirstChild(); c != nil; c = img.FirstChild() {
			parent.InsertBefore(parent, img, c)
		}
		parent.RemoveChild(parent, img)
	}
	src := reader.Source()
	for _, a := range autos {
		parent := a.Parent()
		parent.ReplaceChild(parent, a, ast.NewString(append([]byte(nil), a.Label(src)...)))
	}
}

// blockedURL reports whether dest, as a browser will read it (backslash
// escapes and entities resolved, whitespace and control characters dropped),
// has a scheme the UI never links to.
func blockedURL(dest []byte) bool {
	s := html.UnescapeString(string(util.UnescapePunctuations(dest)))
	s = strings.ToLower(strings.Map(func(r rune) rune {
		if r <= ' ' || r == 0x7f {
			return -1
		}
		return r
	}, s))
	for _, p := range []string{"javascript:", "vbscript:", "data:", "file:"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func (blockTransformer) Transform(doc *ast.Document, reader text.Reader, pc parser.Context) {
	src := reader.Source()
	hr, _ := pc.Get(hitKey).(hitRange)
	if hr.bare {
		return
	}
	starts := []int{0}
	for i, c := range src {
		if c == '\n' && i+1 < len(src) {
			starts = append(starts, i+1)
		}
	}
	total := len(starts)
	lineOf := func(off int) int {
		return sort.Search(len(starts), func(i int) bool { return starts[i] > off })
	}
	blank := func(l int) bool { // 1-based
		end := len(src)
		if l < total {
			end = starts[l] - 1
		}
		return len(bytes.TrimSpace(src[starts[l-1]:end])) == 0
	}
	var blocks []ast.Node
	for c := doc.FirstChild(); c != nil; c = c.NextSibling() {
		blocks = append(blocks, c)
	}
	l1s, ends := make([]int, len(blocks)), make([]int, len(blocks))
	prev := 0 // last content line of the previous block
	for i, c := range blocks {
		if off := firstOffset(c, src); off >= 0 {
			l1s[i] = lineOf(off)
		} else { // no source text (thematic break, empty fence): next text line
			l := prev + 1
			for l < total && blank(l) {
				l++
			}
			l1s[i] = min(max(l, 1), total)
		}
		ends[i] = max(l1s[i], lineOf(max(lastOffset(c)-1, 0)))
		if _, ok := c.(*ast.FencedCodeBlock); ok && ends[i] < total && isFence(src, starts, ends[i]+1, total) {
			ends[i]++ // closing fence
		}
		prev = ends[i]
	}
	first := true
	for i, c := range blocks {
		if _, ok := c.(*ast.LinkReferenceDefinition); ok {
			continue // renders nothing: it belongs to no block, so it is never highlighted
		}
		l2 := total
		if i+1 < len(blocks) {
			l2 = l1s[i+1] - 1
		}
		for l2 > ends[i] && blank(l2) {
			l2--
		}
		l2 = max(l2, ends[i])
		b := &blockNode{l1: l1s[i] + hr.offset, l2: l2 + hr.offset}
		b.hl = hr.lo > 0 && hr.hi >= hr.lo && b.l1 <= hr.hi && b.l2 >= hr.lo
		if b.hl && first {
			b.first, first = true, false
		}
		doc.InsertBefore(doc, c, b)
		doc.RemoveChild(doc, c)
		b.AppendChild(b, c)
	}
}

// isFence reports whether line l (1-based) opens with a code fence marker.
func isFence(src []byte, starts []int, l, total int) bool {
	end := len(src)
	if l < total {
		end = starts[l] - 1
	}
	s := strings.TrimLeft(string(src[starts[l-1]:end]), " ")
	return strings.HasPrefix(s, "```") || strings.HasPrefix(s, "~~~")
}

// firstOffset is the byte offset of the first source text of n, -1 if it has
// none. A fenced code block starts at its opening fence, the line before its
// first content line.
func firstOffset(n ast.Node, src []byte) int {
	if n.Type() == ast.TypeBlock && n.Lines().Len() > 0 {
		off := n.Lines().At(0).Start
		if _, ok := n.(*ast.FencedCodeBlock); ok {
			off = bytes.LastIndexByte(src[:max(off-1, 0)], '\n') + 1
		}
		return off
	}
	if t, ok := n.(*ast.Text); ok {
		return t.Segment.Start
	}
	if f, ok := n.(*ast.FencedCodeBlock); ok && f.Info != nil {
		return f.Info.Segment.Start
	}
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if off := firstOffset(c, src); off >= 0 {
			return off
		}
	}
	return -1
}

// lastOffset is the byte offset just after the last source text of n, 0 if
// it has none.
func lastOffset(n ast.Node) int {
	if n.Type() == ast.TypeBlock && n.Lines().Len() > 0 {
		ls := n.Lines()
		return ls.At(ls.Len() - 1).Stop
	}
	if t, ok := n.(*ast.Text); ok {
		return t.Segment.Stop
	}
	for c := n.LastChild(); c != nil; c = c.PreviousSibling() {
		if off := lastOffset(c); off > 0 {
			return off
		}
	}
	return 0
}
