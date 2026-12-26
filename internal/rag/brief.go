package rag

import (
	"strings"
	"time"
)

// NoteHeader carries the note of a degraded search over HTTP.
const NoteHeader = "X-Any-Rag-Note"

// LexicalFallbackNote is the note of a search that could not embed its query;
// cause says why in a few words.
func LexicalFallbackNote(cause string) string {
	return "vector search is unavailable (embedding provider: " + cause + "), these are lexical results only"
}

// SearchTimeoutNote is the note of a search that stopped at its timeout;
// methods are the ones that did not finish.
func SearchTimeoutNote(after time.Duration, methods []SearchMethod) string {
	names := make([]string, len(methods))
	for i, m := range methods {
		names[i] = string(m)
	}
	return "search timed out after " + after.String() + ": no " + strings.Join(names, " or ") + " results"
}

// BriefHit is a SearchHit cut down to its citation and a short excerpt.
type BriefHit struct {
	ID          ChunkID `json:"id"`
	Collection  string  `json:"collection"`
	Path        string  `json:"path"`
	Score       float64 `json:"score"`
	HeadingPath string  `json:"heading_path"`
	Snippet     string  `json:"snippet"`
	// Part is the number of the part that matched, of Parts.
	Part  int `json:"part"`
	Parts int `json:"parts"`
}

// BriefHits returns the brief form of hits, never nil.
func BriefHits(hits []SearchHit) []BriefHit {
	out := make([]BriefHit, len(hits))
	for i, h := range hits {
		out[i] = BriefHit{h.Chunk.ID, h.Collection, h.Path, h.Score, h.Chunk.HeadingPath, h.Snippet, h.Part.Number, h.Part.Of}
	}
	return out
}

// BriefDocument is a Document cut down to what names it.
type BriefDocument struct {
	Collection string    `json:"collection"`
	Path       string    `json:"path"`
	Title      string    `json:"title,omitempty"`
	Status     DocStatus `json:"status"`
}

// BriefPage is a MetaPage of brief documents.
type BriefPage struct {
	Documents  []BriefDocument `json:"documents"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

// Title is the front matter title of the document, else its meta title.
func (d Document) Title() string {
	if t, ok := d.FrontMatter["title"].(string); ok && t != "" {
		return t
	}
	return d.Meta["title"]
}

// Brief returns the brief form of the page.
func (p MetaPage) Brief() BriefPage {
	out := BriefPage{Documents: make([]BriefDocument, len(p.Documents)), NextCursor: p.NextCursor}
	for i, d := range p.Documents {
		out.Documents[i] = BriefDocument{d.Collection, d.Path, d.Title(), d.Status}
	}
	return out
}
