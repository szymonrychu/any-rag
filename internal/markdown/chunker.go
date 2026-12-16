// Package markdown splits markdown documents into paragraph-level chunks.
//
// Chunk rules: paragraph; fenced or indented code block whole; list: one chunk
// per top-level item including nested items; table whole; block quote as its
// paragraphs with kind "quote"; HTML blocks text-extracted. Headings build the
// heading path and are not chunks. YAML front matter is parsed, not chunked.
package markdown

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/yuin/goldmark/ast"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/util"
	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"
)

// Chunk kinds.
const (
	KindParagraph = "paragraph"
	KindListItem  = "list_item"
	KindCode      = "code"
	KindTable     = "table"
	KindQuote     = "quote"
)

// headingSep joins heading titles in a heading path.
const headingSep = " > "

// Chunk is one retrievable unit. Offsets are into the normalised source
// (see Normalize), lines are 1-based.
type Chunk struct {
	Ordinal     int    `json:"ordinal"`
	Kind        string `json:"kind"`
	HeadingPath string `json:"heading_path"`
	Text        string `json:"text"`
	StartLine   int    `json:"start_line"`
	EndLine     int    `json:"end_line"`
	StartByte   int    `json:"start_byte"`
	EndByte     int    `json:"end_byte"`
	Lang        string `json:"lang,omitempty"`
	Hash        string `json:"chunk_hash"`

	section int // count of headings before the chunk: Merge never crosses one
}

// EmbedText is the text that gets embedded and hashed: heading path, then text.
func (c Chunk) EmbedText() string {
	if c.HeadingPath == "" {
		return c.Text
	}
	return c.HeadingPath + "\n\n" + c.Text
}

// Document is the result of parsing one markdown file.
type Document struct {
	FrontMatter map[string]any
	Chunks      []Chunk
}

// Normalize strips a leading UTF-8 BOM, converts CRLF and CR to LF, applies Unicode NFC and trims trailing
// spaces and tabs from every line.
func Normalize(src []byte) []byte {
	return normalizeText(strings.TrimPrefix(string(src), "\ufeff"))
}

func normalizeText(s string) []byte {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = norm.NFC.String(s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return []byte(strings.Join(lines, "\n"))
}

// Parse normalises src and returns its front matter and chunks.
func Parse(src []byte) (*Document, error) {
	doc := &Document{}
	fm, err := Stream(bytes.NewReader(src), StreamOptions{}, func(c Chunk) error {
		doc.Chunks = append(doc.Chunks, c)
		return nil
	})
	if err != nil {
		return nil, err
	}
	doc.FrontMatter = fm
	return doc, nil
}

const (
	fmOpen       = "---\n"   // opening fence line
	fmEmptyClose = "---\n"   // closing fence directly after the opening one
	fmClose      = "\n---\n" // closing fence line after content
)

// splitFrontMatter splits a leading YAML block fenced by "---" lines. A block
// whose closing fence is missing, or whose content is not a YAML mapping (a
// scalar or list, so a thematic break followed by text), is not front matter:
// the whole source is body. An empty block is empty front matter. Only a
// block that is not valid YAML at all is an error.
func splitFrontMatter(src []byte) (map[string]any, int, error) {
	if !bytes.HasPrefix(src, []byte(fmOpen)) {
		return nil, 0, nil
	}
	rest := src[len(fmOpen):]
	end, after := -1, 0
	if bytes.HasPrefix(rest, []byte(fmEmptyClose)) || bytes.Equal(rest, []byte("---")) {
		end, after = 0, min(len(fmEmptyClose), len(rest))
	} else if i := bytes.Index(rest, []byte(fmClose)); i >= 0 {
		end, after = i+1, i+len(fmClose)
	} else if bytes.HasSuffix(rest, []byte("\n---")) {
		end, after = len(rest)-3, len(rest)
	}
	if end < 0 {
		return nil, 0, nil
	}
	var v any
	if err := yaml.Unmarshal(rest[:end], &v); err != nil {
		return nil, 0, fmt.Errorf("front matter: %w", err)
	}
	switch m := v.(type) {
	case nil:
		return nil, len(fmOpen) + after, nil
	case map[string]any:
		return m, len(fmOpen) + after, nil
	default:
		return nil, 0, nil
	}
}

// walker turns the parsed blocks of one section into chunks. The heading
// stack and ordinal carry over between sections.
type walker struct {
	src      []byte // normalised section source, including front matter in the first one
	base     int    // byte offset in src where the parsed body starts
	absByte  int    // offset of src[0] in the whole normalised source
	absLine  int    // newlines before src[0] in the whole normalised source
	ordinal  int
	emit     func(Chunk) error
	err      error
	headings []string // index = level-1
	section  int      // headings seen so far

	lines lineCache // incremental line counter
}

// lineCache remembers the newline count before a byte offset of w.src.
type lineCache struct{ start, line int }

// rebase points the walker at a new section buffer and resets its line cache.
func (w *walker) rebase(src []byte, base int) {
	w.src, w.base, w.lines = src, base, lineCache{}
}

func (w *walker) block(n ast.Node, inQuote bool) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		w.node(c, inQuote)
	}
}

// node emits the chunks of one block.
func (w *walker) node(c ast.Node, inQuote bool) {
	textKind, itemKind := KindParagraph, KindListItem
	if inQuote {
		textKind, itemKind = KindQuote, KindQuote
	}
	switch v := c.(type) {
	case *ast.Heading:
		w.heading(v)
	case *ast.Paragraph, *ast.TextBlock:
		w.emitLines(c, textKind, "")
	case *ast.FencedCodeBlock:
		w.emitLines(c, KindCode, string(v.Language(w.body())))
	case *ast.CodeBlock:
		w.emitLines(c, KindCode, "")
	case *ast.HTMLBlock:
		// offsets point at the raw HTML block; the text is tag-stripped
		w.emitLines(c, textKind, "")
	case *ast.List:
		for it := v.FirstChild(); it != nil; it = it.NextSibling() {
			w.emitLineSpan(it, itemKind)
		}
	case *ast.Blockquote:
		w.block(v, true)
	case *east.Table:
		w.emitLineSpan(c, KindTable)
	default:
		w.block(c, inQuote)
	}
}

func (w *walker) body() []byte { return w.src[w.base:] }

func (w *walker) heading(h *ast.Heading) {
	var sb strings.Builder
	_ = ast.Walk(h, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch t := n.(type) {
		case *ast.Text:
			sb.Write(util.ResolveEntityNames(util.UnescapePunctuations(t.Segment.Value(w.body()))))
		case *ast.String:
			sb.Write(t.Value)
		}
		return ast.WalkContinue, nil
	})
	if h.Level-1 > len(w.headings) {
		w.headings = append(w.headings, make([]string, h.Level-1-len(w.headings))...)
	}
	w.headings = append(w.headings[:h.Level-1], strings.TrimSpace(sb.String()))
	w.section++
}

func (w *walker) path() string {
	var parts []string
	for _, h := range w.headings {
		if h != "" {
			parts = append(parts, h)
		}
	}
	return strings.Join(parts, headingSep)
}

var tagRe = regexp.MustCompile(`<[^>]*>`)

// emitLines emits a leaf block whose content is its Lines().
func (w *walker) emitLines(n ast.Node, kind, lang string) {
	lines := n.Lines()
	if lines.Len() == 0 {
		return
	}
	body := w.body()
	var parts []string
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		parts = append(parts, strings.TrimRight(string(seg.Value(body)), "\n"))
	}
	start := w.base + lines.At(0).Start
	end := w.base + lines.At(lines.Len()-1).Stop
	end = trimTail(w.src, start, end)
	txt := strings.Join(parts, "\n")
	if _, ok := n.(*ast.HTMLBlock); ok {
		txt = strings.Join(strings.Fields(tagRe.ReplaceAllString(txt, " ")), " ")
	}
	if kind == KindCode {
		txt = strings.TrimRight(txt, "\n")
	}
	if strings.TrimSpace(txt) == "" {
		return
	}
	w.add(kind, lang, txt, start, end)
}

// emitLineSpan emits a container block (list item or table) as raw source
// lines: from the start of its content (after a list marker) to the end of
// the line before the next block in document order, trailing blank lines
// trimmed.
func (w *walker) emitLineSpan(n ast.Node, kind string) {
	body := w.body()
	lo := blockStart(n)
	if lo < 0 {
		return
	}
	hi := len(body)
	for p := n; p != nil; p = p.Parent() {
		if next := p.NextSibling(); next != nil {
			if s := blockStart(next); s >= lo {
				hi = bytes.LastIndexByte(body[:s], '\n') + 1
				break
			}
		}
	}
	hi = trimTail(body, lo, hi)
	w.add(kind, "", string(body[lo:hi]), w.base+lo, w.base+hi)
}

// blockStart is the byte offset where a block's own content starts: a list
// item starts at its first child, a table at its header row. It is -1 for a
// block without content.
func blockStart(n ast.Node) int {
	switch n.(type) {
	case *ast.ListItem, *east.Table:
		if c := n.FirstChild(); c != nil {
			return blockStart(c)
		}
		return -1
	}
	return n.Pos()
}

// trimTail moves end back over trailing blank lines (empty, or only
// whitespace and quote markers) and the final newline, never before start.
func trimTail(b []byte, start, end int) int {
	for end > start {
		ls := bytes.LastIndexByte(b[:end-1], '\n') + 1
		if ls < start {
			ls = start
		}
		if len(bytes.Trim(b[ls:end], " \t>\n")) > 0 {
			break
		}
		end = ls
	}
	for end > start && b[end-1] == '\n' {
		end--
	}
	return end
}

// hashOf is the chunk hash: sha256 of the embed text.
func hashOf(c Chunk) string {
	sum := sha256.Sum256([]byte(c.EmbedText()))
	return hex.EncodeToString(sum[:])
}

func (w *walker) add(kind, lang, txt string, start, end int) {
	if w.err != nil {
		return
	}
	if start < w.lines.start {
		w.lines = lineCache{}
	}
	w.lines.line += bytes.Count(w.src[w.lines.start:start], []byte("\n"))
	w.lines.start = start
	c := Chunk{
		Ordinal:     w.ordinal,
		Kind:        kind,
		HeadingPath: w.path(),
		Text:        txt,
		StartLine:   w.absLine + w.lines.line + 1,
		StartByte:   w.absByte + start,
		EndByte:     w.absByte + end,
		Lang:        lang,
		section:     w.section,
	}
	c.EndLine = c.StartLine + bytes.Count(w.src[start:end], []byte("\n"))
	c.Hash = hashOf(c)
	w.ordinal++
	w.err = w.emit(c)
}

// FrontMatterLen is the byte length of the front matter block (fences
// included) at the start of normalised src, 0 when there is none. It lets a
// reader of the stored text keep the chunk line numbers, which count front
// matter lines.
func FrontMatterLen(src []byte) int {
	_, n, err := splitFrontMatter(src)
	if err != nil {
		return 0
	}
	return n
}
