package local_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/embed/local"
	"github.com/szymonrychu/any-rag/internal/models"
)

const (
	repo = "org/tiny"
	rev  = "r1"
	body = "fixture"
)

func tinyModel() models.Model {
	h := sha256.Sum256([]byte(body))
	return models.Model{Repo: repo, Revision: rev, Dims: 3, MaxTokens: 16, OnnxFile: "m.onnx",
		Files: []models.File{{Path: "m.onnx", SHA256: hex.EncodeToString(h[:])}}}
}

// fakeRunner embeds each text as [len, batch size, 1] and records every call.
type fakeRunner struct {
	calls [][]string
}

func (f *fakeRunner) Run(_ context.Context, texts []string) ([][]float32, error) {
	f.calls = append(f.calls, append([]string(nil), texts...))
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = []float32{float32(len(t)), float32(len(texts)), 1}
	}
	return out, nil
}

type fixture struct {
	mgr    *models.Manager
	hits   *atomic.Int32
	runner *fakeRunner
	loads  *atomic.Int32
	opts   []local.Option
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{hits: &atomic.Int32{}, runner: &fakeRunner{}, loads: &atomic.Int32{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.hits.Add(1)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	f.mgr = models.NewManager(t.TempDir(), models.WithBaseURL(srv.URL), models.WithCatalog(tinyModel()))
	f.opts = []local.Option{local.WithRunnerFactory(func(dir, onnx string) (local.Runner, error) {
		f.loads.Add(1)
		if _, err := os.Stat(dir + "/" + onnx); err != nil {
			return nil, err
		}
		return f.runner, nil
	})}
	return f
}

func (f *fixture) embedder(t *testing.T, mutate func(*config.Embedder)) embed.Embedder {
	t.Helper()
	c := config.Embedder{Kind: config.EmbedderKindLocal, Model: repo}
	if mutate != nil {
		mutate(&c)
	}
	e, err := local.New(c, f.mgr, f.opts...)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestLoadsLazilyAndDownloadsOnFirstUse(t *testing.T) {
	f := newFixture(t)
	e := f.embedder(t, nil)
	if f.loads.Load() != 0 || f.hits.Load() != 0 {
		t.Fatal("constructor must not load or download")
	}
	if _, err := e.EmbedQuery(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if f.hits.Load() == 0 || f.loads.Load() != 1 {
		t.Fatalf("hits %d loads %d, want download and one load", f.hits.Load(), f.loads.Load())
	}
	if _, err := e.EmbedQuery(context.Background(), "again"); err != nil {
		t.Fatal(err)
	}
	if f.loads.Load() != 1 {
		t.Fatalf("loads = %d, want the model loaded once", f.loads.Load())
	}
}

func TestEmbedsInOrderInBoundedBatches(t *testing.T) {
	f := newFixture(t)
	e := f.embedder(t, nil)
	texts := make([]string, 70)
	for i := range texts {
		texts[i] = strings.Repeat("x", i+1)
	}
	vecs, err := e.EmbedDocuments(context.Background(), texts)
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 70 {
		t.Fatalf("got %d vectors", len(vecs))
	}
	for i, v := range vecs {
		if int(v[0]) != i+1 {
			t.Fatalf("vector %d belongs to text of length %d", i, int(v[0]))
		}
	}
	var sizes []int
	for _, c := range f.runner.calls {
		sizes = append(sizes, len(c))
	}
	if fmt.Sprint(sizes) != "[32 32 6]" {
		t.Fatalf("batch sizes = %v, want [32 32 6]", sizes)
	}
}

func TestAppliesPrefixesAndReportsSpace(t *testing.T) {
	f := newFixture(t)
	e := f.embedder(t, func(c *config.Embedder) { c.DocPrefix = "doc: "; c.QueryPrefix = "q: " })
	if _, err := e.EmbedDocuments(context.Background(), []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.EmbedQuery(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(f.runner.calls); got != "[[doc: a] [q: b]]" {
		t.Fatalf("runner saw %v", got)
	}
	sp := e.Space()
	if sp.Provider != config.EmbedderKindLocal || sp.Model != repo || sp.Revision != rev || sp.Dims != 3 || !sp.Normalised || e.MaxTokens() != 16 {
		t.Fatalf("space = %+v max %d", sp, e.MaxTokens())
	}
}

func TestRejectsUnknownModelAndRevisionMismatch(t *testing.T) {
	f := newFixture(t)
	cases := map[string]func(*config.Embedder){
		"unknown model":       func(c *config.Embedder) { c.Model = "org/other" },
		"revision mismatch":   func(c *config.Embedder) { c.Revision = "deadbeef" },
		"dimensions mismatch": func(c *config.Embedder) { c.Dimensions = 512 },
	}
	for name, mut := range cases {
		c := config.Embedder{Kind: config.EmbedderKindLocal, Model: repo}
		mut(&c)
		if _, err := local.New(c, f.mgr, f.opts...); !errors.Is(err, config.ErrInvalid) {
			t.Errorf("%s: err = %v, want config.ErrInvalid", name, err)
		}
	}
}

func TestAcceptsDimensionsOfTheModelOrUnset(t *testing.T) {
	f := newFixture(t)
	for _, dims := range []int{0, tinyModel().Dims} {
		c := config.Embedder{Kind: config.EmbedderKindLocal, Model: repo, Dimensions: dims}
		e, err := local.New(c, f.mgr, f.opts...)
		if err != nil {
			t.Errorf("dimensions %d rejected: %v", dims, err)
		} else if got := e.Space().Dims; got != tinyModel().Dims {
			t.Errorf("dimensions %d: space has %d dims, want %d", dims, got, tinyModel().Dims)
		}
	}
}

func TestChecksumMismatchSurfacesOnFirstUse(t *testing.T) {
	f := newFixture(t)
	bad := tinyModel()
	bad.Files[0].SHA256 = strings.Repeat("0", 64)
	f.mgr = models.NewManager(t.TempDir(), models.WithBaseURL("http://example.invalid"), models.WithCatalog(bad),
		models.WithHTTPClient(&http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		})}))
	e := f.embedder(t, nil)
	if _, err := e.EmbedQuery(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v, want checksum mismatch", err)
	}
	if f.loads.Load() != 0 {
		t.Fatal("model loaded despite refused download")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return r(req) }
