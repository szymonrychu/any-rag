package api_test

import (
	"context"
	"testing"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/client"
	"github.com/szymonrychu/any-rag/internal/rag"
)

type briefSpy struct{ rag.Service }

func (briefSpy) Search(_ context.Context, _ rag.Principal, req rag.SearchRequest) ([]rag.SearchHit, error) {
	*req.Note = rag.LexicalFallbackNote("timeout")
	return []rag.SearchHit{{Chunk: rag.Chunk{ID: "c1", HeadingPath: "H", Text: "full text"}, Collection: "docs", Path: "p.md", Snippet: "s"}}, nil
}

func (briefSpy) FindByMeta(context.Context, rag.Principal, rag.MetaQuery) (rag.MetaPage, error) {
	return rag.MetaPage{Documents: []rag.Document{{Collection: "docs", Path: "p.md", ContentHash: "h", Status: rag.DocStatus("ready"),
		FrontMatter: map[string]any{"title": "T"}}}, NextCursor: "n"}, nil
}

// brief and the search note survive the round trip through the HTTP API.
func TestBriefAndNoteOverHTTP(t *testing.T) {
	ts := newTestServer(t, briefSpy{}, api.Local(rag.Principal{}))
	svc, err := client.New(ts.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	var note string
	hits, err := svc.Search(context.Background(), rag.Principal{}, rag.SearchRequest{Query: "q", Brief: true, Note: &note})
	if err != nil || note != rag.LexicalFallbackNote("timeout") || len(hits) != 1 || hits[0].Chunk.ID != "c1" || hits[0].Chunk.HeadingPath != "H" || hits[0].Chunk.Text != "" {
		t.Fatalf("search = %+v, note %q, %v", hits, note, err)
	}
	pg, err := svc.FindByMeta(context.Background(), rag.Principal{}, rag.MetaQuery{Key: "k", Brief: true})
	if err != nil || pg.NextCursor != "n" || len(pg.Documents) != 1 || pg.Documents[0].Title() != "T" || pg.Documents[0].ContentHash != "" {
		t.Fatalf("find = %+v, %v", pg, err)
	}
}
