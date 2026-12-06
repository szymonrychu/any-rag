package engine_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/metrics"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// A processed job and a failed job move their counters, by kind.
func TestJobMetricsCountProcessedAndFailedJobs(t *testing.T) {
	for name, tc := range map[string]struct {
		emb  func(stub) embed.Embedder
		want []string
	}{
		"processed": {func(s stub) embed.Embedder { return s }, []string{
			`anyrag_job_duration_seconds_count{kind="embed_document"} 1`,
			`anyrag_jobs{kind="embed_document",state="done"} 1`,
			`anyrag_embedder_request_duration_seconds_count{embedder="e"} 1`,
		}},
		"failed": {func(s stub) embed.Embedder { return shortEmbedder{s} }, []string{
			`anyrag_job_failures_total{kind="embed_document"} 1`,
			`anyrag_jobs{kind="embed_document",state="failed"} 1`,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := stubConfig(config.Database{Driver: "sqlite", URL: "file:" + filepath.Join(t.TempDir(), "a.db")}, "a")
			m := metrics.New("test", "abc")
			e, err := engine.New(context.Background(), &cfg, engine.WithMetrics(m), engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) {
				return tc.emb(stub{model: c.Model, embedded: new(atomic.Int64)}), nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = e.Close() })
			_, _ = e.Ingest(context.Background(), e.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: birds, Wait: true})
			rec := httptest.NewRecorder()
			m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			for _, w := range tc.want {
				if !strings.Contains(rec.Body.String(), w+"\n") {
					t.Errorf("metrics lack %q:\n%s", w, rec.Body.String())
				}
			}
		})
	}
}
