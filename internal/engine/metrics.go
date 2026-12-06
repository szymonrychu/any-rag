package engine

import (
	"context"
	"time"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/metrics"
	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// timed records every run of h as a job of kind.
func (e *Engine) timed(kind rag.JobKind, h queue.Handler) queue.Handler {
	if e.metrics == nil {
		return h
	}
	return func(ctx context.Context, j queue.Claimed) error {
		start := time.Now()
		err := h(ctx, j)
		e.metrics.Job(string(kind), time.Since(start), err)
		return err
	}
}

// measured records the requests of emb under the embedder's config name.
func (e *Engine) measured(name string, emb embed.Embedder) embed.Embedder {
	if e.metrics == nil {
		return emb
	}
	return measuredEmbedder{Embedder: emb, name: name, m: e.metrics}
}

type measuredEmbedder struct {
	embed.Embedder
	name string
	m    *metrics.Metrics
}

func (r measuredEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	start := time.Now()
	v, err := r.Embedder.EmbedDocuments(ctx, texts)
	r.m.Embed(r.name, time.Since(start), err)
	return v, err
}

func (r measuredEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	start := time.Now()
	v, err := r.Embedder.EmbedQuery(ctx, text)
	r.m.Embed(r.name, time.Since(start), err)
	return v, err
}
