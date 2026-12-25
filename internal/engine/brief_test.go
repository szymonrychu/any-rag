package engine_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// downStub embeds documents but no query once down is set.
type downStub struct {
	stub
	down *atomic.Bool
}

var errDown = fmt.Errorf("embeddings: %w", context.DeadlineExceeded)

func (s downStub) EmbedQuery(ctx context.Context, t string) ([]float32, error) {
	if s.down.Load() {
		return nil, errDown
	}
	return s.stub.EmbedQuery(ctx, t)
}

func TestSearchFallsBackToLexicalWhenTheQueryCannotBeEmbedded(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	var down atomic.Bool
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	e, err := engine.New(ctx, &cfg, engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) {
		return downStub{stub{model: c.Model, embedded: &n}, &down}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	p := e.LocalPrincipal()
	if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	down.Store(true)

	var note string
	hits, err := e.Search(ctx, p, rag.SearchRequest{Query: "purr", Note: &note})
	if err != nil || len(hits) == 0 || hits[0].Path != "cats.md" || !hits[0].LexicalMatched || note != rag.LexicalFallbackNote("timeout") {
		t.Fatalf("hits %+v, note %q, err %v; want the lexical hit and the note", hits, note, err)
	}
	for _, m := range []rag.SearchMethod{rag.SearchVector, rag.SearchGraph} {
		if _, err := e.Search(ctx, p, rag.SearchRequest{Query: "purr", Methods: []rag.SearchMethod{m}}); !errors.Is(err, errDown) {
			t.Fatalf("%s without lexical = %v, want the embedder error", m, err)
		}
	}
}
