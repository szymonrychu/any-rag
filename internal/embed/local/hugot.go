package local

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/knights-analytics/hugot"
	"github.com/knights-analytics/hugot/backends"
	"github.com/knights-analytics/hugot/options"
	"github.com/knights-analytics/hugot/pipelines"
)

// Shape buckets: the pure-Go backend compiles and caches one graph per input
// shape, which costs about 130 MB each. Padding every batch up to one of these
// batch and sequence sizes caps the cache at len(batch) * len(seq) graphs.
var (
	batchBuckets    = []int{1, 8, batchSize}
	sequenceBuckets = []int{16, 32, 64, 128, 256}
)

type hugotRunner struct {
	mu       sync.Mutex // a pipeline is not safe for concurrent runs
	session  *hugot.Session
	pipeline *pipelines.FeatureExtractionPipeline
}

func newHugot(dir, onnxFile string) (Runner, error) {
	ctx := context.Background()
	s, err := hugot.NewGoSession(ctx,
		options.WithGoMLXBatchBuckets(batchBuckets),
		options.WithGoMLXSequenceBuckets(sequenceBuckets))
	if err != nil {
		return nil, fmt.Errorf("start hugot session: %w", err)
	}
	p, err := s.NewPipeline(backends.PipelineConfig[*pipelines.FeatureExtractionPipeline]{
		ModelPath:    dir,
		Name:         "any-rag-local-" + filepath.Base(dir),
		OnnxFilename: filepath.Base(onnxFile),
		Options:      []backends.PipelineOption[*pipelines.FeatureExtractionPipeline]{pipelines.WithNormalization()},
	})
	if err != nil {
		_ = s.Destroy()
		return nil, fmt.Errorf("build embedding pipeline: %w", err)
	}
	return &hugotRunner{session: s, pipeline: p}, nil
}

func (r *hugotRunner) Run(ctx context.Context, texts []string) ([][]float32, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out, err := r.pipeline.RunPipeline(ctx, texts)
	if err != nil {
		return nil, err
	}
	return out.Embeddings, nil
}
