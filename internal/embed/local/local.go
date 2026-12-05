// Package local is the in-process embedder: the pure-Go hugot backend running
// sentence-transformers/all-MiniLM-L6-v2 (fp32 ONNX). Model files come from the
// pinned cache in package models and are downloaded on first use.
package local

import (
	"context"
	"fmt"
	"sync"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/models"
)

// batchSize bounds how many texts one forward pass sees: the pure-Go backend
// allocates per shape, so a fixed upper bound keeps memory flat.
const batchSize = 32

// Runner turns raw texts into unit-length vectors. The hugot implementation is
// the default; tests substitute a fake.
type Runner interface {
	Run(ctx context.Context, texts []string) ([][]float32, error)
}

// Option customises New.
type Option func(*Embedder)

// WithRunnerFactory replaces the hugot runner; it receives the model directory
// and the ONNX file path relative to it.
func WithRunnerFactory(f func(dir, onnxFile string) (Runner, error)) Option {
	return func(e *Embedder) { e.factory = f }
}

// Embedder implements embed.Embedder over a lazily loaded Runner.
type Embedder struct {
	cfg     config.Embedder
	model   models.Model
	mgr     *models.Manager
	factory func(dir, onnxFile string) (Runner, error)

	mu     sync.Mutex
	runner Runner
}

// New validates the config against the pinned catalog. It neither downloads
// nor loads anything: the model is fetched (when missing) and loaded on the
// first embedding call, so commands that never embed pay nothing.
func New(c config.Embedder, mgr *models.Manager, opts ...Option) (*Embedder, error) {
	m, ok := mgr.Lookup(c.Model)
	if !ok {
		return nil, fmt.Errorf("%w: local model %q is not in the catalog", config.ErrInvalid, c.Model)
	}
	if c.Revision != "" && c.Revision != m.Revision {
		return nil, fmt.Errorf("%w: local model %q is pinned to revision %s, config asks for %s", config.ErrInvalid, c.Model, m.Revision, c.Revision)
	}
	if c.Dimensions != 0 && c.Dimensions != m.Dims {
		return nil, fmt.Errorf("%w: local model %q has %d dimensions, config dimensions is %d", config.ErrInvalid, c.Model, m.Dims, c.Dimensions)
	}
	e := &Embedder{cfg: c, model: m, mgr: mgr, factory: newHugot}
	for _, o := range opts {
		o(e)
	}
	return e, nil
}

// Factory adapts New to embed.WithLocal.
func Factory(mgr *models.Manager, opts ...Option) func(config.Embedder) (embed.Embedder, error) {
	return func(c config.Embedder) (embed.Embedder, error) { return New(c, mgr, opts...) }
}

// Space identifies the vectors: the pinned revision, 384 dims, always normalised.
func (e *Embedder) Space() embed.Space {
	return embed.Space{
		Provider: config.EmbedderKindLocal, Model: e.model.Repo, Revision: e.model.Revision,
		Dims: e.model.Dims, Normalised: true, DocPrefix: e.cfg.DocPrefix, QueryPrefix: e.cfg.QueryPrefix,
	}
}

// MaxTokens is the model's input limit.
func (e *Embedder) MaxTokens() int { return e.model.MaxTokens }

// EmbedDocuments embeds texts in order, in batches of at most 32.
func (e *Embedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	return e.embed(ctx, texts, e.cfg.DocPrefix)
}

// EmbedQuery embeds one query text.
func (e *Embedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	v, err := e.embed(ctx, []string{text}, e.cfg.QueryPrefix)
	if err != nil {
		return nil, err
	}
	return v[0], nil
}

func (e *Embedder) embed(ctx context.Context, texts []string, prefix string) ([][]float32, error) {
	r, err := e.load(ctx)
	if err != nil {
		return nil, err
	}
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += batchSize {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("local embed: %w", err)
		}
		batch := make([]string, 0, batchSize)
		for _, t := range texts[start:min(start+batchSize, len(texts))] {
			batch = append(batch, prefix+t)
		}
		vecs, err := r.Run(ctx, batch)
		if err != nil {
			return nil, fmt.Errorf("local embed: %w", err)
		}
		if len(vecs) != len(batch) {
			return nil, fmt.Errorf("local embed: got %d vectors for %d inputs", len(vecs), len(batch))
		}
		for _, v := range vecs {
			if len(v) != e.model.Dims {
				return nil, fmt.Errorf("local embed: got %d dimensions, model has %d", len(v), e.model.Dims)
			}
		}
		out = append(out, vecs...)
	}
	return out, nil
}

// load pulls the model when it is not cached and builds the runner once.
func (e *Embedder) load(ctx context.Context) (Runner, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runner != nil {
		return e.runner, nil
	}
	if err := e.mgr.Pull(ctx, e.model.Repo); err != nil {
		return nil, err
	}
	r, err := e.factory(e.mgr.Dir(e.model), e.model.OnnxFile)
	if err != nil {
		return nil, fmt.Errorf("load local model: %w", err)
	}
	e.runner = r
	return r, nil
}
