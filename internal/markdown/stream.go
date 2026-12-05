package markdown

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
)

const (
	// DefaultSectionBytes is the size at which Stream starts looking for a
	// safe boundary to close the current section.
	DefaultSectionBytes = 256 << 10
	// maxFrontMatterBytes bounds how long Stream waits for a closing front
	// matter fence before treating the leading block as body.
	maxFrontMatterBytes = 1 << 20
)

// StreamOptions tunes Stream.
type StreamOptions struct {
	// SectionBytes is the soft section size; zero means DefaultSectionBytes.
	SectionBytes int
}

// Stream reads markdown from r and calls emit for every chunk, in order, with
// the same chunks, offsets and hashes Parse returns for the whole input.
// Memory is bounded by the largest section: input is cut into sections at
// safe boundaries, a blank line outside a fenced code block followed by an
// ATX heading or a plain paragraph line at column 0, once the section holds
// SectionBytes. Each section is parsed alone; the heading stack, ordinal and
// offsets carry over. An error from emit stops the stream and is returned.
func Stream(r io.Reader, opts StreamOptions, emit func(Chunk) error) (map[string]any, error) {
	target := opts.SectionBytes
	if target <= 0 {
		target = DefaultSectionBytes
	}
	s := &streamer{
		w:      &walker{emit: emit},
		target: target,
		md:     goldmark.New(goldmark.WithExtensions(extension.Table)),
	}
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	first := true
	for {
		line = line[:0]
		var err error
		for {
			var part []byte
			part, err = br.ReadSlice('\n')
			line = append(line, part...)
			if !errors.Is(err, bufio.ErrBufferFull) {
				break
			}
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if len(line) > 0 {
			if first {
				line = bytes.TrimPrefix(line, []byte("\xef\xbb\xbf"))
				first = false
			}
			if err := s.feed(line); err != nil {
				return nil, err
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	if err := s.flush(); err != nil {
		return nil, err
	}
	return s.fm, nil
}

type streamer struct {
	w      *walker
	md     goldmark.Markdown
	target int
	buf    []byte
	fm     map[string]any
	nlines int // lines fed so far

	fence    fence  // open fenced code block, if any
	htmlEnd  []byte // lower-case end marker of an open HTML block (types 1-5)
	listCol  int    // content column of the last top-level list marker, 0 outside a list
	sawBlank bool   // a blank line outside a fence ends the buffer
	fmOpen   bool   // inside a possible leading front matter block
}

// feed normalises one raw line (a lone CR inside it makes several) and adds it.
func (s *streamer) feed(raw []byte) error {
	nl := bytes.HasSuffix(raw, []byte("\n"))
	body := bytes.TrimSuffix(raw, []byte("\n"))
	if nl {
		body = bytes.TrimSuffix(body, []byte("\r"))
	}
	if !isPlain(body) {
		body = normalizeText(string(body))
	}
	for {
		part, rest, more := bytes.Cut(body, []byte("\n"))
		if more && len(rest) == 0 && !nl { // trailing lone CR ends the last line
			return s.add(part, true)
		}
		if err := s.add(part, nl || more); err != nil {
			return err
		}
		if !more {
			return nil
		}
		body = rest
	}
}

func isPlain(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 || c == '\r' {
			return false
		}
	}
	return len(b) == 0 || (b[len(b)-1] != ' ' && b[len(b)-1] != '\t')
}

func (s *streamer) add(line []byte, nl bool) error {
	if s.nlines == 0 && string(line) == "---" && nl {
		s.fmOpen = true
	} else if s.fmOpen && (string(line) == "---" || len(s.buf) > maxFrontMatterBytes) {
		s.fmOpen = false
	}
	s.nlines++
	if !s.fence.open() && s.htmlEnd == nil && s.sawBlank && !s.fmOpen && len(s.buf) >= s.target && safeStart(line) {
		if err := s.flush(); err != nil {
			return err
		}
	}
	s.buf = append(s.buf, line...)
	if nl {
		s.buf = append(s.buf, '\n')
	}
	s.track(line)
	return nil
}

// fence is an open fenced code block: its character, opening run length,
// quote depth, and the largest indent a closing fence may have.
type fence struct {
	char      byte // 0 when no fence is open
	n         int
	depth     int
	maxCloser int
}

func (f fence) open() bool { return f.char != 0 }

// closes reports whether line closes f; ended is true when the line left the
// quote the fence opened in, which ends the fence without being a closer.
func (f fence) closes(line []byte) (closer, ended bool) {
	rest, depth := stripQuotes(line, f.depth)
	if depth < f.depth {
		return false, true
	}
	ind, rest := leadingCols(rest)
	if ind > f.maxCloser || len(rest) == 0 || rest[0] != f.char {
		return false, false
	}
	n := runLen(rest, f.char)
	return n >= f.n && len(bytes.Trim(rest[n:], " \t")) == 0, false
}

// track updates the fence, HTML block and blank-line state with an added line.
func (s *streamer) track(line []byte) {
	if s.htmlEnd != nil {
		if bytes.Contains(bytes.ToLower(line), s.htmlEnd) {
			s.htmlEnd = nil
		}
		return
	}
	if s.fence.open() {
		closer, ended := s.fence.closes(line)
		if !ended {
			if closer {
				s.fence = fence{}
			}
			return
		}
		s.fence = fence{}
	}
	rest, depth := stripQuotes(line, 1<<30)
	if f, ok := s.fenceStart(rest, depth); ok {
		s.fence, s.sawBlank = f, false
		return
	}
	if end := s.htmlStart(rest); end != nil {
		if !bytes.Contains(bytes.ToLower(rest), end) {
			s.htmlEnd = end
		}
		s.sawBlank = false
		return
	}
	s.sawBlank = len(bytes.Trim(line, " \t")) == 0
	if !s.sawBlank && depth == 0 {
		ind, r := leadingCols(rest)
		switch m := markerLen(r); {
		case m > 0 && ind <= 3:
			s.listCol = ind + m
		case ind == 0:
			s.listCol = 0
		}
	}
}

// fenceStart recognises an opening code fence in rest (quote markers already
// stripped), possibly after list markers.
func (s *streamer) fenceStart(rest []byte, depth int) (fence, bool) {
	col, marked := 0, false
	for {
		ind, r := leadingCols(rest)
		col += ind
		m := markerLen(r)
		if m == 0 {
			rest = r
			break
		}
		col, marked, rest = col+m, true, r[m:]
	}
	if len(rest) == 0 || (rest[0] != '`' && rest[0] != '~') {
		return fence{}, false
	}
	n := runLen(rest, rest[0])
	if n < 3 || (rest[0] == '`' && bytes.IndexByte(rest[n:], '`') >= 0) {
		return fence{}, false
	}
	maxCloser := 3
	switch {
	case marked:
		maxCloser = col + 3
	case s.listCol > 0:
		maxCloser = s.listCol + 3
	}
	if !marked && col > maxCloser {
		return fence{}, false
	}
	return fence{char: rest[0], n: n, depth: depth, maxCloser: maxCloser}, true
}

// htmlStart returns the lower-case end marker of a CommonMark HTML block of
// type 1 to 5 starting at rest, or nil.
func (s *streamer) htmlStart(rest []byte) []byte {
	ind, r := leadingCols(rest)
	if ind > 3+s.listCol || len(r) == 0 || r[0] != '<' {
		return nil
	}
	l := bytes.ToLower(r[:min(len(r), 16)])
	for _, tag := range []string{"<pre", "<script", "<style", "<textarea"} {
		if bytes.HasPrefix(l, []byte(tag)) {
			if rest := l[len(tag):]; len(rest) == 0 || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '>' {
				return []byte("</" + tag[1:] + ">")
			}
		}
	}
	switch {
	case bytes.HasPrefix(l, []byte("<!--")):
		return []byte("-->")
	case bytes.HasPrefix(l, []byte("<?")):
		return []byte("?>")
	case bytes.HasPrefix(l, []byte("<![cdata[")):
		return []byte("]]>")
	case len(l) > 2 && l[1] == '!' && l[2] >= 'a' && l[2] <= 'z':
		return []byte(">")
	}
	return nil
}

// stripQuotes removes up to max leading block quote markers from line and
// returns the rest and how many it removed.
func stripQuotes(line []byte, max int) ([]byte, int) {
	depth := 0
	for depth < max {
		ind, r := leadingCols(line)
		if ind > 3 || len(r) == 0 || r[0] != '>' {
			break
		}
		r = r[1:]
		if len(r) > 0 && (r[0] == ' ' || r[0] == '\t') {
			r = r[1:]
		}
		line, depth = r, depth+1
	}
	return line, depth
}

// leadingCols returns the indent of b in columns (tab stops of 4) and the rest.
func leadingCols(b []byte) (int, []byte) {
	col := 0
	for i, c := range b {
		switch c {
		case ' ':
			col++
		case '\t':
			col += 4 - col%4
		default:
			return col, b[i:]
		}
	}
	return col, nil
}

// markerLen returns the length of a bullet or ordered list marker at the start
// of b plus the spaces after it, or 0.
func markerLen(b []byte) int {
	i := 0
	switch {
	case len(b) > 0 && (b[0] == '-' || b[0] == '+' || b[0] == '*'):
		i = 1
	default:
		for i < len(b) && i < 9 && b[i] >= '0' && b[i] <= '9' {
			i++
		}
		if i == 0 || i >= len(b) || (b[i] != '.' && b[i] != ')') {
			return 0
		}
		i++
	}
	if i >= len(b) || (b[i] != ' ' && b[i] != '\t') {
		return 0
	}
	for i < len(b) && (b[i] == ' ' || b[i] == '\t') {
		i++
	}
	return i
}

func runLen(t []byte, c byte) int {
	n := 0
	for n < len(t) && t[n] == c {
		n++
	}
	return n
}

// safeStart reports whether line, after a blank line, starts a block that
// cannot continue the previous one: an ATX heading, or a paragraph line at
// column 0 that is no list marker, quote, table, HTML, indented code or fence.
func safeStart(line []byte) bool {
	if len(line) == 0 {
		return false
	}
	if line[0] == '#' {
		return true
	}
	r := rune(line[0])
	return line[0] >= 0x80 || unicode.IsLetter(r)
}

// flush parses the buffered section and emits its chunks.
func (s *streamer) flush() error {
	if len(s.buf) == 0 {
		return nil
	}
	w := s.w
	w.src, w.base, w.lastStart, w.lastLine = s.buf, 0, 0, 0
	if w.absByte == 0 && s.nlines > 0 && s.fm == nil {
		fm, body, err := splitFrontMatter(s.buf)
		if err != nil {
			return err
		}
		s.fm, w.base = fm, body
	}
	root := s.md.Parser().Parse(text.NewReader(s.buf[w.base:]))
	w.block(root, false)
	if w.err != nil {
		return w.err
	}
	w.absByte += len(s.buf)
	w.absLine += bytes.Count(s.buf, []byte("\n"))
	s.buf = s.buf[:0]
	return nil
}
