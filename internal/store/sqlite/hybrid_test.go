package sqlite_test

import (
	"context"
	"slices"
	"testing"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/search"
	"github.com/szymonrychu/any-rag/internal/store"
)

// On an identifier-heavy corpus the embedding blurs the identifier: the vector
// list puts the chunk that names it below look-alikes, while the lexical list
// finds it first, so the fused ranking beats vector search alone.
func TestHybridRanksIdentifierChunkAboveVectorOnly(t *testing.T) {
	ctx := context.Background()
	s := openWith(t)
	p := rag.Principal{Subject: "u", TenantID: "default", Groups: []string{"r"}}
	space, err := s.RegisterSpace(ctx, embed.Space{Provider: "stub", Model: "hybrid", Dims: 2}, 256)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateCollection(ctx, p, rag.CollectionSpec{Name: "docs"}, space); err != nil {
		t.Fatal(err)
	}
	// The query vector is (1, 0); "target" names the identifier but sits 4th by cosine.
	docs := []struct {
		path, text string
		vec        []float32
	}{
		{"a.md", "connection troubleshooting overview", []float32{1, 0.05}},
		{"b.md", "network error handling guide", []float32{1, 0.1}},
		{"c.md", "retry and timeout advice", []float32{1, 0.15}},
		{"target.md", "ERR_CONN_RESET_4217 means the peer closed the socket", []float32{1, 0.6}},
		{"e.md", "unrelated deployment notes", []float32{0, 1}},
	}
	for _, d := range docs {
		w := store.DocumentWrite{Ref: rag.DocRef{Collection: "docs", Path: d.path}, ContentHash: d.path, OriginInstanceID: "o", ReadGroups: []string{"r"},
			Chunks: []rag.Chunk{{ID: rag.ChunkID(d.path), Kind: rag.KindParagraph, ChunkHash: d.path, Text: d.text}}}
		if _, err := s.PutDocument(ctx, p, w); err != nil {
			t.Fatal(err)
		}
		if err := s.PutEmbeddings(ctx, p, space, []store.Embedding{{ChunkHash: d.path, Vector: d.vec}}); err != nil {
			t.Fatal(err)
		}
	}
	vec, err := s.KNN(ctx, p, store.VectorQuery{Space: space, Collections: []string{"docs"}, Vector: []float32{1, 0}, K: 5})
	if err != nil {
		t.Fatal(err)
	}
	lex, err := s.Lexical(ctx, p, store.LexicalQuery{Collections: []string{"docs"}, Query: "ERR_CONN_RESET_4217", K: 5})
	if err != nil {
		t.Fatal(err)
	}
	var vecIDs, lexIDs []rag.ChunkID
	for _, h := range vec {
		vecIDs = append(vecIDs, h.ChunkID)
	}
	for _, h := range lex {
		lexIDs = append(lexIDs, h.ChunkID)
	}
	fused := search.Fuse(0, vecIDs, lexIDs)
	if got := slices.Index(vecIDs, "target.md"); got != 3 {
		t.Fatalf("fixture: target is at vector rank %d, want 3", got)
	}
	if fused[0].ChunkID != "target.md" {
		t.Errorf("hybrid top = %v, want target.md (vector order %v)", fused[0].ChunkID, vecIDs)
	}
}
