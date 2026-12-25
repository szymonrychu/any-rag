package engine_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/szymonrychu/any-rag/internal/rag"
)

func TestGetDocumentPartsJoinToTheContent(t *testing.T) {
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var n atomic.Int64
			e := open(t, stubConfig(db(t), "a"), &n)
			p := e.LocalPrincipal()
			files := []rag.IngestFile{{Path: "long.md", Content: []byte(strings.Repeat("lorem ipsum ", 750) + "\n")}}
			if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: files, Wait: true}); err != nil {
				t.Fatal(err)
			}
			doc, err := e.GetDocument(ctx, p, rag.DocRef{Collection: "docs", Path: "long.md"}, rag.GetOptions{Parts: true})
			if err != nil {
				t.Fatal(err)
			}
			var joined strings.Builder
			for _, s := range doc.PartSpans {
				joined.WriteString(doc.Content[s.Start:s.End])
			}
			if len(doc.PartSpans) < 5 || joined.String() != doc.Content {
				t.Fatalf("%d parts, joined %d of %d bytes", len(doc.PartSpans), joined.Len(), len(doc.Content))
			}
			hits, err := e.Search(ctx, p, rag.SearchRequest{Query: "lorem"})
			if err != nil || len(hits) != 1 {
				t.Fatalf("hits %+v, %v", hits, err)
			}
			c, err := e.GetChunk(ctx, p, hits[0].Chunk.ID)
			if err != nil || c.Part != 1 || c.LastPart != c.Parts || c.Parts != len(doc.PartSpans) || len(c.PartSpans) != c.Parts {
				t.Fatalf("chunk part %d to %d of %d, %d spans, %v", c.Part, c.LastPart, c.Parts, len(c.PartSpans), err)
			}
		})
	}
}
