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

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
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

// HeadingSep joins heading titles in a heading path.
const HeadingSep = " > "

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
	s := strings.TrimPrefix(string(src), "\ufeff")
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
	src = Normalize(src)
	fm, body, err := splitFrontMatter(src)
	if err != nil {
		return nil, err
	}
	doc := &Document{FrontMatter: fm}
	w := &walker{
		src:  src,
		base: body,
		doc:  doc,
	}
	md := goldmark.New(goldmark.WithExtensions(extension.Table))
	root := md.Parser().Parse(text.NewReader(src[body:]))
	w.block(root, false)
	return doc, nil
}

const (
	fmOpen     = "---\n"   // opening fence line
	fmCloseBOL = "---\n"   // closing fence directly after the opening one
	fmClose    = "\n---\n" // closing fence line after content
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
	if bytes.HasPrefix(rest, []byte(fmCloseBOL)) || bytes.Equal(rest, []byte("---")) {
		end, after = 0, min(len(fmCloseBOL), len(rest))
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

type walker struct {
	src      []byte // normalised source, including front matter
	base     int    // byte offset where the parsed body starts
	doc      *Document
	headings []string // index = level-1
}

func (w *walker) block(n ast.Node, inQuote bool) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch v := c.(type) {
		case *ast.Heading:
			w.heading(v)
		case *ast.Paragraph, *ast.TextBlock:
			kind := KindParagraph
			if inQuote {
				kind = KindQuote
			}
			w.emitLines(c, kind, "")
		case *ast.FencedCodeBlock:
			w.emitLines(c, KindCode, string(v.Language(w.body())))
		case *ast.CodeBlock:
			w.emitLines(c, KindCode, "")
		case *ast.HTMLBlock:
			kind := KindParagraph
			if inQuote {
				kind = KindQuote
			}
			// offsets point at the raw HTML block; the text is tag-stripped
			w.emitLines(c, kind, "")
		case *ast.List:
			kind := KindListItem
			if inQuote {
				kind = KindQuote
			}
			for it := v.FirstChild(); it != nil; it = it.NextSibling() {
				w.emitExtent(it, kind)
			}
		case *ast.Blockquote:
			w.block(v, true)
		case *east.Table:
			w.emitExtent(c, KindTable)
		default:
			w.block(c, inQuote)
		}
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
}

func (w *walker) path() string {
	var parts []string
	for _, h := range w.headings {
		if h != "" {
			parts = append(parts, h)
		}
	}
	return strings.Join(parts, HeadingSep)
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
	end = trimTrailingNewlines(w.src, start, end)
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

// emitExtent emits a container block whose raw source is the span of its
// descendants' lines and inline text.
func (w *walker) emitExtent(n ast.Node, kind string) {
	lo, hi := -1, -1
	body := w.body()
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		note := func(s, e int) {
			if lo < 0 || s < lo {
				lo = s
			}
			if e > hi {
				hi = e
			}
		}
		if fc, ok := c.(*ast.FencedCodeBlock); ok && fc.Lines().Len() > 0 {
			// the fence lines are not part of Lines(): cover them too
			ls := fc.Lines()
			first, last := ls.At(0).Start, ls.At(ls.Len()-1).Stop
			if cs := bytes.LastIndexByte(body[:first], '\n') + 1; cs > 0 {
				ps := bytes.LastIndexByte(body[:cs-1], '\n') + 1
				if k := bytes.IndexAny(body[ps:cs], "`~"); k >= 0 {
					note(ps+k, ps+k)
				}
			}
			if last < len(body) {
				line := body[last:]
				if i := bytes.IndexByte(line, '\n'); i >= 0 {
					line = line[:i]
				}
				if t := bytes.TrimLeft(line, " \t>"); bytes.HasPrefix(t, []byte("```")) || bytes.HasPrefix(t, []byte("~~~")) {
					note(last, last+len(line))
				}
			}
		}
		if t, ok := c.(*ast.Text); ok {
			note(t.Segment.Start, t.Segment.Stop)
		} else if c.Type() == ast.TypeBlock {
			ls := c.Lines()
			for i := 0; i < ls.Len(); i++ {
				note(ls.At(i).Start, ls.At(i).Stop)
			}
		}
		return ast.WalkContinue, nil
	})
	if lo < 0 {
		return
	}
	if kind == KindTable {
		// widen to whole lines so the header row and pipes are kept
		lo = bytes.LastIndexByte(body[:lo], '\n') + 1
		if i := bytes.IndexByte(body[hi:], '\n'); i >= 0 {
			hi += i
		} else {
			hi = len(body)
		}
	}
	hi = trimTrailingNewlines(body, lo, hi)
	w.add(kind, "", string(body[lo:hi]), w.base+lo, w.base+hi)
}

// trimTrailingNewlines moves end back over newlines, never before start.
func trimTrailingNewlines(b []byte, start, end int) int {
	for end > start && b[end-1] == '\n' {
		end--
	}
	return end
}

func (w *walker) add(kind, lang, txt string, start, end int) {
	c := Chunk{
		Ordinal:     len(w.doc.Chunks),
		Kind:        kind,
		HeadingPath: w.path(),
		Text:        txt,
		StartLine:   bytes.Count(w.src[:start], []byte("\n")) + 1,
		StartByte:   start,
		EndByte:     end,
		Lang:        lang,
	}
	c.EndLine = c.StartLine + strings.Count(string(w.src[start:end]), "\n")
	sum := sha256.Sum256([]byte(c.EmbedText()))
	c.Hash = hex.EncodeToString(sum[:])
	w.doc.Chunks = append(w.doc.Chunks, c)
}
