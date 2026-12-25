package engine

import (
	"cmp"
	"context"
	"strings"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/markdown"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// minWindowTokens is the smallest window a text refused for its length is cut to.
const minWindowTokens = 64 //nolint:unused // for the cutting of refused texts

// windowLimit is the tokens a window may take: what the embedder takes less the
// prefix it prepends; 0 when its limit is unknown.
func windowLimit(emb embed.Embedder, prefix string) int {
	limit := emb.MaxTokens()
	if limit <= 0 {
		return 0
	}
	return max(limit-markdown.EstimateTokens(prefix), 1)
}

// docParts are the chunks of a document with the numbering of its parts.
type docParts struct {
	ref    rag.DocRef
	chunks []rag.Chunk
	pieces [][]markdown.Piece // pieces[i] are those of chunks[i]
	total  int
}

func (e *Engine) docParts(ctx context.Context, p rag.Principal, ref rag.DocRef) (docParts, error) {
	d, err := e.st.GetDocument(ctx, p, ref)
	if err != nil {
		return docParts{}, err
	}
	chunks, err := e.st.ListChunks(ctx, p, ref)
	if err != nil {
		return docParts{}, err
	}
	dp := docParts{ref: ref, chunks: chunks}
	dp.pieces, dp.total = markdown.Number(int(d.SizeBytes), asMarkdown(chunks))
	return dp, nil
}

// part is piece number piece of chunk number chunk.
func (d docParts) part(chunk, piece int) rag.Part {
	c, pc := d.chunks[chunk], d.pieces[chunk][piece]
	text := c.Text[pc.Start:pc.End]
	start := min(c.StartLine+strings.Count(c.Text[:pc.Start], "\n"), c.EndLine)
	end := c.EndLine
	if pc.End < len(c.Text) {
		end = min(start+strings.Count(strings.TrimRight(text, "\n"), "\n"), c.EndLine)
	}
	if text == c.Text {
		text = ""
	}
	return rag.Part{Number: pc.Number, Of: d.total, StartLine: start, EndLine: end, Text: text}
}

// around are the parts from number-n to number+n of the document, number itself
// left out. Chunks inside an earlier one have no parts of their own.
func (d docParts) around(number, n int) []rag.ContextChunk {
	var out []rag.ContextChunk
	end := 0
	for i, c := range d.chunks {
		if c.EndByte <= end {
			continue
		}
		end = c.EndByte
		for j, pc := range d.pieces[i] {
			if pc.Number == number || pc.Number < number-n || pc.Number > number+n {
				continue
			}
			part := d.part(i, j)
			out = append(out, rag.ContextChunk{Ordinal: c.Ordinal, StartLine: part.StartLine, EndLine: part.EndLine,
				Text: cmp.Or(part.Text, c.Text), Part: part.Number})
		}
	}
	return out
}

func asMarkdown(chunks []rag.Chunk) []markdown.Chunk {
	out := make([]markdown.Chunk, len(chunks))
	for i, c := range chunks {
		out[i] = markdown.Chunk{Text: c.Text, StartByte: c.StartByte, EndByte: c.EndByte}
	}
	return out
}

// GetDocument returns a readable document.
func (e *Engine) GetDocument(ctx context.Context, p rag.Principal, ref rag.DocRef, opt rag.GetOptions) (rag.Document, error) {
	d, err := e.st.GetDocument(ctx, p, ref)
	if err != nil || !opt.Content && !opt.Parts || d.Deleted {
		return d, err
	}
	d.Content, err = e.st.DocumentContent(ctx, p, ref)
	if err != nil || !opt.Parts {
		return d, err
	}
	chunks, err := e.st.ListChunks(ctx, p, ref)
	if err != nil {
		return d, err
	}
	for _, s := range markdown.Parts(d.Content, asMarkdown(chunks)) {
		d.PartSpans = append(d.PartSpans, rag.PartSpan{Start: s.Start, End: s.End})
	}
	return d, nil
}

// GetChunk returns a readable chunk with the numbers of its parts.
func (e *Engine) GetChunk(ctx context.Context, p rag.Principal, id rag.ChunkID) (rag.Chunk, error) {
	c, err := e.st.GetChunk(ctx, p, id)
	if err != nil {
		return c, err
	}
	refs, err := e.st.DocRefs(ctx, p, []rag.DocumentID{c.DocumentID})
	if err != nil {
		return c, err
	}
	d, err := e.docParts(ctx, p, refs[c.DocumentID])
	if err != nil {
		return c, err
	}
	for i, other := range d.chunks {
		if other.ID != c.ID {
			continue
		}
		pieces := d.pieces[i]
		first := d.part(i, 0)
		c.Part, c.LastPart, c.Parts = first.Number, pieces[len(pieces)-1].Number, first.Of
		if len(pieces) > 1 {
			for _, pc := range pieces {
				c.PartSpans = append(c.PartSpans, rag.PartSpan{Start: pc.Start, End: pc.End})
			}
		}
	}
	return c, nil
}
