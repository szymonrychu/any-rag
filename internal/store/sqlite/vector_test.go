package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// Embeddings stored before migration 00003 have no vec0 rows; registering the
// space again (as every start does) backfills them, once.
func TestRegisterSpaceBackfillsVec0FromEmbeddings(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "any-rag.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p := rag.Principal{Subject: "u", TenantID: "default", Admin: true}
	sp := embed.Space{Provider: "stub", Model: "m", Dims: 3}
	space, err := s.RegisterSpace(ctx, sp, 256)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateCollection(ctx, p, rag.CollectionSpec{Name: "c"}, space); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutDocument(ctx, p, store.DocumentWrite{Ref: rag.DocRef{Collection: "c", Path: "a.md"}, ContentHash: "a", OriginInstanceID: "o",
		Chunks: []rag.Chunk{{ID: "a#0", Kind: rag.KindParagraph, ChunkHash: "h", Text: "h"}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutEmbeddings(ctx, p, space, []store.Embedding{{ChunkHash: "h", Vector: []float32{1, 0, 0}}, {ChunkHash: "h", Window: 1, Vector: []float32{0, 1, 0}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.rw.ExecContext(ctx, "DELETE FROM "+vecTable(space)); err != nil { // as before migration 00003
		t.Fatal(err)
	}
	for range 2 {
		if _, err := s.RegisterSpace(ctx, sp, 256); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := s.ro.QueryRowContext(ctx, "SELECT count(*) FROM "+vecTable(space)).Scan(&n); err != nil || n != 2 {
		t.Errorf("vec0 rows after two backfills = %d, %v; want 2", n, err)
	}
	got, err := s.KNN(ctx, p, store.VectorQuery{Space: space, Collections: []string{"c"}, Vector: []float32{1, 0, 0}, K: 1})
	if err != nil || len(got) != 1 || got[0].ChunkID != "a#0" {
		t.Errorf("KNN after backfill = %v, %v", got, err)
	}
}
