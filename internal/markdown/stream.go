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
		if err != nil && err != io.EOF {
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
		if err == io.EOF {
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

	fenceChar byte // 0 outside a fence
	fenceLen  int
	sawBlank  bool // a blank line outside a fence ends the buffer
	fmOpen    bool // inside a possible leading front matter block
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
	if s.fenceChar == 0 && s.sawBlank && !s.fmOpen && len(s.buf) >= s.target && safeStart(line) {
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

// track updates the fence and blank-line state with an added line.
func (s *streamer) track(line []byte) {
	t := bytes.TrimLeft(line, " \t>")
	if s.fenceChar != 0 {
		if n := fenceRun(t, s.fenceChar); n >= s.fenceLen && len(bytes.Trim(t, string(s.fenceChar))) == 0 {
			s.fenceChar = 0
		}
		return
	}
	if len(t) > 0 && (t[0] == '`' || t[0] == '~') {
		if n := fenceRun(t, t[0]); n >= 3 {
			s.fenceChar, s.fenceLen = t[0], n
			s.sawBlank = false
			return
		}
	}
	s.sawBlank = len(bytes.Trim(line, " \t")) == 0
}

func fenceRun(t []byte, c byte) int {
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
