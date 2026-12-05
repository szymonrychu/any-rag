package markdown

import (
	"bufio"
	"bytes"
	"errors"
	"io"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

const (
	// DefaultSectionBytes is the buffer size at which Stream parses and emits
	// every complete top-level block.
	DefaultSectionBytes = 256 << 10
	// maxSectionBytes caps the buffer: a single top-level block (or front
	// matter) larger than this is cut at the cap, so chunks may then differ
	// from Parse of the whole input.
	maxSectionBytes = 4 << 20
)

// StreamOptions tunes Stream.
type StreamOptions struct {
	// SectionBytes is the soft section size; zero means DefaultSectionBytes.
	SectionBytes int
}

// Stream reads markdown from r and calls emit for every chunk, in order, with
// the same chunks, offsets and hashes Parse returns for the whole input.
// Input is buffered in whole lines; once the buffer holds SectionBytes it is
// parsed with goldmark and every top-level block before the last one is
// emitted, because a later line can only extend the last block. The last
// block and anything after it start the next buffer; the heading stack,
// ordinal and offsets carry over. A buffer with a single block keeps reading,
// up to maxSectionBytes. Memory is bounded by the largest top-level block
// (capped) plus SectionBytes. Known difference from Parse: a link reference
// definition only resolves links in its own section, which matters only for
// heading titles. An error from emit stops the stream and is returned.
func Stream(r io.Reader, opts StreamOptions, emit func(Chunk) error) (map[string]any, error) {
	return stream(r, opts, maxSectionBytes, emit)
}

// stream is Stream with an explicit buffer cap, so tests can reach it cheaply.
func stream(r io.Reader, opts StreamOptions, maxBytes int, emit func(Chunk) error) (map[string]any, error) {
	target := opts.SectionBytes
	if target <= 0 {
		target = DefaultSectionBytes
	}
	s := &streamer{
		w:      &walker{emit: emit},
		target: target,
		max:    maxBytes,
		next:   target,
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
	if err := s.process(true); err != nil {
		return nil, err
	}
	return s.fm, nil
}

type streamer struct {
	w      *walker
	md     goldmark.Markdown
	target int
	max    int // buffer cap
	next   int // buffer size that triggers the next parse
	buf    []byte
	base   int // start of the body in buf: after front matter, else 0
	fm     map[string]any
	fmDone bool // front matter decided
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
	s.buf = append(s.buf, line...)
	if nl {
		s.buf = append(s.buf, '\n')
	}
	if len(s.buf) < s.next {
		return nil
	}
	return s.process(false)
}

// grow defers the next parse until the buffer has grown by at least a section
// and at least doubled, so a long block costs linear, not quadratic, parsing.
func (s *streamer) grow() {
	s.next = len(s.buf) + max(s.target, len(s.buf))
}

// process parses the buffer and emits every top-level block before the last
// one. The last block may still grow with later input, so it and everything
// after it stay buffered. With eof, or once the buffer exceeds
// maxSectionBytes, the whole buffer is emitted.
func (s *streamer) process(eof bool) error {
	full := eof || len(s.buf) > s.max
	if !s.fmDone {
		if !full && bytes.HasPrefix(s.buf, []byte(fmOpen)) && !fmClosed(s.buf) {
			s.grow()
			return nil
		}
		fm, body, err := splitFrontMatter(s.buf)
		if err != nil {
			return err
		}
		s.fm, s.base, s.fmDone = fm, body, true
	}
	body := s.buf[s.base:]
	root := s.md.Parser().Parse(text.NewReader(body))
	var stop ast.Node
	cut := len(s.buf)
	if !full {
		stop = lastOpen(root)
		switch {
		case stop == nil && len(bytes.TrimSpace(body)) == 0:
			// only blank lines: nothing to emit, drop them
		case stop == nil || stop.PreviousSibling() == nil:
			s.grow()
			return nil
		default:
			cut = s.base + bytes.LastIndexByte(body[:blockStart(stop)], '\n') + 1
		}
	}
	w := s.w
	w.rebase(s.buf, s.base)
	for c := root.FirstChild(); c != stop; c = c.NextSibling() {
		w.node(c, false)
	}
	if w.err != nil {
		return w.err
	}
	w.absByte += cut
	w.absLine += bytes.Count(s.buf[:cut], []byte("\n"))
	s.buf = s.buf[:copy(s.buf, s.buf[cut:])]
	s.base = 0
	s.next = len(s.buf) + s.target
	return nil
}

// lastOpen returns the last top-level block of root, the one later input
// may still extend. A table is made from a paragraph when that closes, and
// the lines before its header stay a paragraph, so a table directly after a
// paragraph counts as part of it.
func lastOpen(root ast.Node) ast.Node {
	n := root.LastChild()
	for n != nil {
		if _, ok := n.(*east.Table); !ok {
			break
		}
		p, ok := n.PreviousSibling().(*ast.Paragraph)
		if !ok {
			break
		}
		n = p
	}
	return n
}

// fmClosed reports whether buf, which starts with a front matter fence, holds
// its closing fence.
func fmClosed(buf []byte) bool {
	rest := buf[len(fmOpen):]
	return bytes.HasPrefix(rest, []byte(fmEmptyClose)) || bytes.Contains(rest, []byte(fmClose))
}
