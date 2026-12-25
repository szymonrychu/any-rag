package engine_test

import (
	"context"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// fragile drops the connection on any request holding the word "poison", and
// on every request while down is above zero.
type fragile struct {
	stub
	down *atomic.Int64
}

func (f fragile) EmbedDocuments(ctx context.Context, ts []string) ([][]float32, error) {
	if f.down.Add(-1) >= 0 {
		return nil, syscall.ECONNREFUSED
	}
	for _, t := range ts {
		if strings.Contains(t, "poison") {
			return nil, syscall.ECONNRESET
		}
	}
	return f.stub.EmbedDocuments(ctx, ts)
}

func openFragile(t *testing.T, db config.Database, down *atomic.Int64) *engine.Engine {
	t.Helper()
	var n atomic.Int64
	cfg := stubConfig(db, "a")
	e, err := engine.New(context.Background(), &cfg,
		engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) {
			return fragile{stub: stub{model: c.Model, embedded: &n}, down: down}, nil
		}),
		engine.WithProbeSleep(func(context.Context, time.Duration) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func wantStatus(t *testing.T, e *engine.Engine, want map[string]rag.DocStatus) {
	t.Helper()
	for path, status := range want {
		d, err := e.GetDocument(context.Background(), e.LocalPrincipal(), rag.DocRef{Collection: "docs", Path: path}, rag.GetOptions{})
		if err != nil || d.Status != status {
			t.Errorf("%s: status %q, %v; want %q", path, d.Status, err, status)
		}
	}
}

func TestAChunkThatBreaksTheEmbedderIsIsolated(t *testing.T) {
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var down atomic.Int64
			e := openFragile(t, db(t), &down)
			p := e.LocalPrincipal()
			files := append([]rag.IngestFile{{Path: "bad.md", Content: []byte("# Bad\n\npoison\n")}}, corpus...)
			files = append(files, birds...)
			_, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: files, Wait: true})
			if err == nil || !strings.Contains(err.Error(), "connection reset") {
				t.Fatalf("ingest err = %v, want the cause of the failed chunk", err)
			}
			wantStatus(t, e, map[string]rag.DocStatus{"bad.md": rag.DocFailed, "cats.md": rag.DocReady, "dogs.md": rag.DocReady, "birds.md": rag.DocReady})
			// The failed chunk is not sent again with later work.
			later := []rag.IngestFile{{Path: "fish.md", Content: []byte("# Fish\n\nFish swim.\n")}}
			if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: later, Wait: true}); err != nil {
				t.Fatalf("later ingest: %v", err)
			}
		})
	}
}

func TestAnEmbedderOutageFailsNoDocument(t *testing.T) {
	// The number of requests the embedder refuses, and what one run leaves.
	for name, c := range map[string]struct {
		down int64
		job  rag.JobStatus
		docs rag.DocStatus
	}{
		"it comes back while the job waits": {down: 3, job: rag.JobDone, docs: rag.DocReady},
		"it stays down":                     {down: 1000, job: rag.JobQueued, docs: rag.DocPending},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var down atomic.Int64
			down.Store(c.down)
			e := openFragile(t, databases(t)["sqlite"](t), &down)
			p := e.LocalPrincipal()
			res, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: corpus})
			if err != nil {
				t.Fatal(err)
			}
			if err := e.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			j, err := e.Job(ctx, p, res.JobIDs[0])
			if err != nil || j.Status != c.job {
				t.Fatalf("job = %+v, %v; want %s", j, err, c.job)
			}
			wantStatus(t, e, map[string]rag.DocStatus{"cats.md": c.docs, "dogs.md": c.docs})
		})
	}
}
