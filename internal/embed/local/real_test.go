package local_test

import (
	"context"
	"math"
	"os"
	"testing"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed/local"
	"github.com/szymonrychu/any-rag/internal/models"
)

// TestMiniLMEmbedsOffline runs the real model. It is skipped unless
// ANY_RAG_TEST_LOCAL_MODEL is set (the optional "local-model" CI job), and
// reuses ANY_RAG_TEST_MODEL_CACHE when given. After the pull the HTTP client
// is replaced by one that fails, proving the embedding itself is offline.
func TestMiniLMEmbedsOffline(t *testing.T) {
	if os.Getenv("ANY_RAG_TEST_LOCAL_MODEL") == "" {
		t.Skip("set ANY_RAG_TEST_LOCAL_MODEL=1 to run the real MiniLM test")
	}
	cache := os.Getenv("ANY_RAG_TEST_MODEL_CACHE")
	if cache == "" {
		cache = t.TempDir()
	}
	if err := models.NewManager(cache).Pull(context.Background(), models.MiniLM.Repo); err != nil {
		t.Fatal(err)
	}
	offline := models.NewManager(cache, models.WithBaseURL("http://127.0.0.1:1"))
	e, err := local.New(config.Embedder{Kind: config.EmbedderKindLocal, Model: models.MiniLM.Repo}, offline)
	if err != nil {
		t.Fatal(err)
	}
	vecs, err := e.EmbedDocuments(context.Background(), []string{
		"The cat sat on the mat.", "A kitten rests on a rug.", "Quarterly revenue grew by twelve percent.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 3 || len(vecs[0]) != 384 {
		t.Fatalf("got %d vectors of %d dims", len(vecs), len(vecs[0]))
	}
	dot := func(a, b []float32) float64 {
		var s float64
		for i := range a {
			s += float64(a[i]) * float64(b[i])
		}
		return s
	}
	if n := dot(vecs[0], vecs[0]); math.Abs(n-1) > 1e-3 {
		t.Fatalf("norm^2 = %f, want 1", n)
	}
	if similar, unrelated := dot(vecs[0], vecs[1]), dot(vecs[0], vecs[2]); similar <= unrelated {
		t.Fatalf("cat/kitten %f must beat cat/revenue %f", similar, unrelated)
	}
}
