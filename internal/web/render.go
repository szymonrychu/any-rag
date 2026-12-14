package web

import (
	"bytes"
	"html/template"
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

type hitRange struct{ lo, hi, offset int }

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
	goldmark.WithParserOptions(parser.WithASTTransformers(util.Prioritized(blockTransformer{}, 100))),
	goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(blockRenderer{}, 100))),
	// No html.WithUnsafe: raw HTML is dropped and dangerous URLs are emptied.
)

// renderMarkdown renders stored markdown to HTML. It is the only place the UI
// produces template.HTML. Each top-level block is wrapped in a div carrying
// its source lines (data-l1, data-l2) numbered as the chunker numbers them,
// front matter lines included. Blocks overlapping lines lo to hi (1-based,
// inclusive; hi < lo means none) get class hl and the first of them id hit.
// Front matter is not rendered: the page shows it in its own panel.
func renderMarkdown(content string, lo, hi int) template.HTML {
	norm := markdown.Normalize([]byte(content))
	fmLines := bytes.Count(norm[:markdown.FrontMatterLen(norm)], []byte("\n"))
	// Render the text with only its line endings normalised: Normalize also
	// trims trailing spaces, which would lose hard line breaks. The line
	// numbers are the same either way.
	body := []byte(strings.ReplaceAll(strings.ReplaceAll(strings.TrimPrefix(content, "\ufeff"), "\r\n", "\n"), "\r", "\n"))
	for range fmLines {
		body = body[bytes.IndexByte(body, '\n')+1:]
	}
	pc := parser.NewContext()
	pc.Set(hitKey, hitRange{lo, hi, fmLines})
	var buf bytes.Buffer
	if err := mdRenderer.Convert(body, &buf, parser.WithContext(pc)); err != nil {
		return ""
	}
	return template.HTML(buf.String()) //nolint:gosec // goldmark without WithUnsafe drops raw HTML and empties dangerous URLs
}

func (blockTransformer) Transform(doc *ast.Document, reader text.Reader, pc parser.Context) {
	src := reader.Source()
	hr, _ := pc.Get(hitKey).(hitRange)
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
