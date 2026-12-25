package engine_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
)

func TestSearchNamesThePartThatMatched(t *testing.T) {
	long := strings.Repeat("Plain filler words. ", 350) + "A zebra appears. " + strings.Repeat("Plain filler words. ", 100)
	src := "# One\n\nShort start.\n\n# Two\n\n" + long + "\n\n# Three\n\nShort end.\n"
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var n atomic.Int64
			e := open(t, stubConfig(db(t), "a"), &n)
			p := e.LocalPrincipal()
			if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{{Path: "a.md", Content: []byte(src)}}, Wait: true}); err != nil {
				t.Fatal(err)
			}
			hits, err := e.Search(ctx, p, rag.SearchRequest{Query: "zebra", Methods: []rag.SearchMethod{rag.SearchLexical}, Context: 1})
			if err != nil || len(hits) != 1 {
				t.Fatalf("hits %+v, %v", hits, err)
			}
			h := hits[0]
			if text := h.PartText(); !strings.Contains(text, "zebra") || len(text) > 3000 || !strings.Contains(h.Snippet, "zebra") {
				t.Fatalf("part text %d bytes, snippet %q; want the passage with zebra", len(text), h.Snippet)
			}
			d, err := e.GetDocument(ctx, p, rag.DocRef{Collection: "docs", Path: "a.md"}, rag.GetOptions{Parts: true})
			if err != nil || h.Part.Of != len(d.PartSpans) || h.Part.Number < 1 || h.Part.Number > len(d.PartSpans) {
				t.Fatalf("part %+v, %d spans, %v", h.Part, len(d.PartSpans), err)
			}
			if s := d.PartSpans[h.Part.Number-1]; !strings.Contains(d.Content[s.Start:s.End], "zebra") {
				t.Fatalf("part %d of the document does not hold zebra", h.Part.Number)
			}
			var got []int
			for _, c := range h.Context {
				got = append(got, c.Part)
			}
			if want := []int{h.Part.Number - 1, h.Part.Number + 1}; !slices.Equal(got, want) {
				t.Fatalf("context parts %v, want %v", got, want)
			}
			if b := rag.BriefHits(hits)[0]; b.Part != h.Part.Number || b.Parts != h.Part.Of {
				t.Fatalf("brief hit %+v lacks the part", b)
			}
		})
	}
}

// queryStub keeps the last query text it was asked to embed.
type queryStub struct {
	stub
	query *string
}

func (s queryStub) EmbedQuery(ctx context.Context, t string) ([]float32, error) {
	*s.query = t
	return s.stub.EmbedQuery(ctx, t)
}

func TestALongQueryIsCutForVectorSearch(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	var sent, note string
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	e, err := engine.New(ctx, &cfg, engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) {
		return queryStub{stub{model: c.Model, embedded: &n}, &sent}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	p := e.LocalPrincipal()
	if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	query := strings.Repeat("postman bark ", 77)
	hits, err := e.Search(ctx, p, rag.SearchRequest{Query: query, Methods: []rag.SearchMethod{rag.SearchVector}, Note: &note})
	if err != nil || len(hits) == 0 || hits[0].Path != "dogs.md" {
		t.Fatalf("hits %+v, %v", hits, err)
	}
	if len(sent) > 192 || !strings.HasSuffix(note, "vector search used its first "+strconv.Itoa(len(sent))+" bytes") {
		t.Fatalf("embedded %d bytes, note %q", len(sent), note)
	}
}
