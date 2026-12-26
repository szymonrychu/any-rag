package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/models"
	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// stub is a deterministic bag-of-words embedder: each word adds to the
// dimension its hash picks, so texts sharing words are close.
type stub struct {
	model    string
	embedded *atomic.Int64
}

const stubDims = 32

func (s stub) Space() embed.Space {
	return embed.Space{Provider: "stub", Model: s.model, Dims: stubDims}
}
func (s stub) MaxTokens() int { return 64 }
func (s stub) EmbedQuery(_ context.Context, t string) ([]float32, error) {
	return vector(t), nil
}

func (s stub) EmbedDocuments(_ context.Context, ts []string) ([][]float32, error) {
	s.embedded.Add(int64(len(ts)))
	out := make([][]float32, len(ts))
	for i, t := range ts {
		out[i] = vector(t)
	}
	return out, nil
}

func vector(t string) []float32 {
	v := make([]float32, stubDims)
	for i := range v {
		v[i] = 0.01
	}
	for _, w := range strings.Fields(strings.ToLower(t)) {
		h := fnv.New32a()
		_, _ = h.Write([]byte(strings.Trim(w, ".,#")))
		v[h.Sum32()%stubDims]++
	}
	return v
}

// databases are the drivers under test: sqlite always, postgres when
// ANY_RAG_TEST_POSTGRES_URL names a server (CI), each on a fresh database.
func databases(t *testing.T) map[string]func(t *testing.T) config.Database {
	return map[string]func(t *testing.T) config.Database{
		"sqlite": func(t *testing.T) config.Database {
			return config.Database{Driver: "sqlite", URL: "file:" + filepath.Join(t.TempDir(), "sub", "a.db")}
		},
		"postgres": func(t *testing.T) config.Database {
			base := os.Getenv("ANY_RAG_TEST_POSTGRES_URL")
			if base == "" {
				t.Skip("ANY_RAG_TEST_POSTGRES_URL not set; the Postgres engine is proven in CI")
			}
			admin, err := sql.Open("pgx", base)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = admin.Close() })
			// A generated name, never user input (gosec G201).
			name := "engine_" + strings.ReplaceAll(uuid.NewString(), "-", "")
			if _, err := admin.Exec(fmt.Sprintf("CREATE DATABASE %s", name)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = admin.Exec(fmt.Sprintf("DROP DATABASE %s WITH (FORCE)", name)) })
			u, err := url.Parse(base)
			if err != nil {
				t.Fatal(err)
			}
			u.Path = "/" + name
			return config.Database{Driver: "postgres", URL: u.String()}
		},
	}
}

// stubConfig declares collection docs on a stub embedder of the given model.
func stubConfig(db config.Database, model string) config.Config {
	cfg := config.Default()
	cfg.Database = db
	cfg.Embedders = map[string]config.Embedder{"e": {Kind: config.EmbedderKindLocal, Model: model}}
	cfg.Collections = []config.Collection{{Name: "docs", Embedder: "e"}}
	cfg.Access.Rules = []config.AccessRule{{Collection: "*", Path: "**", Read: []string{"r"}, Write: []string{"w"}}}
	return cfg
}

func open(t *testing.T, cfg config.Config, embedded *atomic.Int64) *engine.Engine {
	t.Helper()
	e, err := engine.New(context.Background(), &cfg, engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) {
		return stub{model: c.Model, embedded: embedded}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

var corpus = []rag.IngestFile{
	{Path: "cats.md", Content: []byte("# Cats\n\nCats purr and chase mice.\n")},
	{Path: "dogs.md", Content: []byte("# Dogs\n\nDogs bark at the postman.\n")},
}

func TestIngestThenSearchEveryMode(t *testing.T) {
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var n atomic.Int64
			e := open(t, stubConfig(db(t), "a"), &n)
			p := e.LocalPrincipal()
			if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
				t.Fatal(err)
			}
			for _, mode := range [][]rag.SearchMethod{nil, {rag.SearchVector, rag.SearchLexical}, {rag.SearchVector}, {rag.SearchLexical}, {rag.SearchGraph, rag.SearchLexical}} {
				hits, err := e.Search(ctx, p, rag.SearchRequest{Query: "postman bark", Methods: mode})
				if err != nil {
					t.Fatalf("mode %q: %v", mode, err)
				}
				if len(hits) == 0 || hits[0].Path != "dogs.md" || hits[0].Collection != "docs" || !strings.Contains(hits[0].Chunk.Text, "postman") {
					t.Fatalf("mode %q: hits = %+v, want dogs.md first", mode, hits)
				}
				if !strings.Contains(hits[0].Snippet, "postman") {
					t.Fatalf("mode %q: snippet = %q, want an excerpt naming the match", mode, hits[0].Snippet)
				}
			}
			if _, err := e.Search(ctx, p, rag.SearchRequest{Query: "x", Methods: []rag.SearchMethod{"fuzzy"}}); err == nil {
				t.Fatal("unknown mode accepted")
			}
			for _, q := range []string{"", "  \t\n"} {
				if _, err := e.Search(ctx, p, rag.SearchRequest{Query: q}); !errors.Is(err, rag.ErrInvalid) {
					t.Fatalf("query %q: err = %v, want ErrInvalid", q, err)
				}
			}
		})
	}
}

func TestUnchangedContentIsANoOp(t *testing.T) {
	writers := map[string]func(e *engine.Engine) rag.Principal{
		"local principal": (*engine.Engine).LocalPrincipal,
		"write-only writer": func(*engine.Engine) rag.Principal {
			return rag.Principal{Subject: "w", TenantID: "default", Groups: []string{"w"}}
		},
	}
	for name, writer := range writers {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var n atomic.Int64
			e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
			p := e.LocalPrincipal()
			if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
				t.Fatal(err)
			}
			embedded := n.Load()
			res, err := e.Ingest(ctx, writer(e), rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true})
			if err != nil || len(res.JobIDs) != 0 || len(res.Unchanged) != len(corpus) {
				t.Fatalf("re-ingest = %+v, %v; want no job and %d unchanged", res, err, len(corpus))
			}
			doc, err := e.GetDocument(ctx, p, rag.DocRef{Collection: "docs", Path: "cats.md"}, rag.GetOptions{})
			if err != nil || doc.Version != 1 || doc.Status != rag.DocReady || n.Load() != embedded {
				t.Fatalf("after re-ingest: %+v, %v, embedded %d (was %d)", doc, err, n.Load(), embedded)
			}
		})
	}
}

// hookStore runs onSettled once, the first time MissingEmbeddings finds
// nothing, and fails embed enqueues while failEnqueue is set.
type hookStore struct {
	store.Store
	onSettled   func()
	failEnqueue bool
	deleteErr   error // returned by DeleteDocument when set
}

func (h *hookStore) DeleteDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) error {
	if h.deleteErr != nil {
		return h.deleteErr
	}
	return h.Store.DeleteDocument(ctx, p, ref)
}

func (h *hookStore) MissingEmbeddings(ctx context.Context, p rag.Principal, col, after string, limit int) ([]rag.Chunk, error) {
	out, err := h.Store.MissingEmbeddings(ctx, p, col, after, limit)
	if err == nil && len(out) == 0 && h.onSettled != nil {
		f := h.onSettled
		h.onSettled = nil
		f()
	}
	return out, err
}

func (h *hookStore) EnqueueJob(ctx context.Context, p rag.Principal, e queue.Enqueue) (rag.JobID, error) {
	if h.failEnqueue && e.Kind == rag.JobEmbedDocument {
		return "", errors.New("crashed before the enqueue")
	}
	return h.Store.EnqueueJob(ctx, p, e)
}

func openHooked(t *testing.T, cfg config.Config, embedded *atomic.Int64, h *hookStore) *engine.Engine {
	t.Helper()
	e, err := engine.New(context.Background(), &cfg,
		engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) { return stub{model: c.Model, embedded: embedded}, nil }),
		engine.WithStoreWrapper(func(s store.Store) store.Store { h.Store = s; return h }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

var birds = []rag.IngestFile{{Path: "birds.md", Content: []byte("# Birds\n\nBirds sing at dawn.\n")}}

// wantSearchable requires birds.md to be ready and the top vector hit.
func wantSearchable(t *testing.T, e *engine.Engine) {
	t.Helper()
	ctx := context.Background()
	p := e.LocalPrincipal()
	if doc, err := e.GetDocument(ctx, p, rag.DocRef{Collection: "docs", Path: "birds.md"}, rag.GetOptions{}); err != nil || doc.Status != rag.DocReady {
		t.Fatalf("birds.md = %+v, %v; want ready", doc, err)
	}
	hits, err := e.Search(ctx, p, rag.SearchRequest{Query: "birds sing dawn", Methods: []rag.SearchMethod{rag.SearchVector}})
	if err != nil || len(hits) == 0 || hits[0].Path != "birds.md" {
		t.Fatalf("vector search = %+v, %v; want birds.md first", hits, err)
	}
}

func TestDocWrittenWhileTheEmbedJobRunsIsEmbedded(t *testing.T) {
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var n atomic.Int64
			h := &hookStore{}
			e := openHooked(t, stubConfig(db(t), "a"), &n, h)
			p := e.LocalPrincipal()
			// The write lands after the running job's last check and
			// coalesces into it.
			h.onSettled = func() {
				if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: birds}); err != nil {
					t.Error(err)
				}
			}
			if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
				t.Fatal(err)
			}
			wantSearchable(t, e)
		})
	}
}

func TestDocSavedWithoutAJobIsEmbeddedAfterRestart(t *testing.T) {
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			dbc := db(t)
			var n atomic.Int64
			first := openHooked(t, stubConfig(dbc, "a"), &n, &hookStore{failEnqueue: true})
			if _, err := first.Ingest(ctx, first.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: birds}); err == nil {
				t.Fatal("ingest succeeded although its enqueue failed")
			}
			_ = first.Close()

			e := open(t, stubConfig(dbc, "a"), &n)
			if err := e.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			wantSearchable(t, e)
		})
	}
}

func TestModelChangeReembedsTheCollection(t *testing.T) {
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			dbc := db(t)
			var a, b atomic.Int64
			first := open(t, stubConfig(dbc, "a"), &a)
			if _, err := first.Ingest(ctx, first.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
				t.Fatal(err)
			}
			_ = first.Close()

			e := open(t, stubConfig(dbc, "b"), &b)
			p := e.LocalPrincipal()
			ref := rag.DocRef{Collection: "docs", Path: "dogs.md"}
			if doc, err := e.GetDocument(ctx, p, ref, rag.GetOptions{}); err != nil || doc.Status != rag.DocPending {
				t.Fatalf("after model change: %+v, %v; want pending", doc, err)
			}
			if err := e.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			if b.Load() == 0 {
				t.Fatal("the new model embedded nothing")
			}
			hits, err := e.Search(ctx, p, rag.SearchRequest{Query: "postman bark", Methods: []rag.SearchMethod{rag.SearchVector}})
			if err != nil || len(hits) == 0 || hits[0].Path != "dogs.md" {
				t.Fatalf("vector search after re-embed = %+v, %v", hits, err)
			}
		})
	}
}

func TestChangedRulesRestampAtStartup(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	cfg.Access.Rules[0].Read = []string{"old"}
	first := open(t, cfg, &n)
	if _, err := first.Ingest(ctx, first.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	_ = first.Close()

	cfg.Access.Rules[0].Read = []string{"new"}
	e := open(t, cfg, &n)
	if err := e.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	reader := rag.Principal{Subject: "r", TenantID: "default", Groups: []string{"new"}}
	if _, err := e.GetDocument(ctx, reader, rag.DocRef{Collection: "docs", Path: "cats.md"}, rag.GetOptions{}); err != nil {
		t.Fatalf("new group cannot read after the startup restamp: %v", err)
	}
}

func TestRollingUpdateRestampIsRequeuedWhenOldWorkerSwallowsIt(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	cfg.Access.Rules[0].Read = []string{"old"}
	oldPod := open(t, cfg, &n)
	if _, err := oldPod.Ingest(ctx, oldPod.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}

	cfg.Access.Rules[0].Read = []string{"new"}
	newPod := open(t, cfg, &n)
	if err := oldPod.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	reader := rag.Principal{Subject: "r", TenantID: "default", Groups: []string{"new"}}
	ref := rag.DocRef{Collection: "docs", Path: "cats.md"}
	if _, err := newPod.GetDocument(ctx, reader, ref, rag.GetOptions{}); err == nil {
		t.Fatal("old pod's worker restamped with the new rules")
	}

	if err := newPod.EnqueueStale(ctx); err != nil {
		t.Fatal(err)
	}
	if err := newPod.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := newPod.GetDocument(ctx, reader, ref, rag.GetOptions{}); err != nil {
		t.Fatalf("new group cannot read after the periodic check: %v", err)
	}
}

func TestLocalPrincipalComesFromConfig(t *testing.T) {
	cases := []struct {
		name             string
		groups, admins   []string
		allGroups, admin bool
	}{
		{"default wildcard matches every rule", nil, nil, true, false},
		{"admin group resolves to admin", []string{"ops"}, []string{"ops"}, false, true},
		{"plain groups", []string{"eng"}, nil, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Database = databases(t)["sqlite"](t)
			if tc.groups != nil {
				cfg.Local.Principal.Groups = tc.groups
			}
			cfg.Access.Admins = tc.admins
			p := open(t, cfg, nil).LocalPrincipal()
			if p.AllGroups != tc.allGroups || p.Admin != tc.admin || p.TenantID != rag.TenantID(cfg.Tenancy.DefaultTenant) || p.Subject != "local" {
				t.Fatalf("local principal = %+v", p)
			}
		})
	}
}

func TestLocalEmbedderIsBuiltFromConfig(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	cfg.Database = databases(t)["sqlite"](t)
	cfg.Models.CacheDir = t.TempDir()
	cfg.Embedders = map[string]config.Embedder{"mini": {Kind: config.EmbedderKindLocal, Model: models.MiniLM.Repo}}
	e, err := engine.New(ctx, &cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	if _, err := e.CreateCollection(ctx, e.LocalPrincipal(), rag.CollectionSpec{Name: "docs", Embedder: "mini"}); err != nil {
		t.Fatalf("collection on the local MiniLM: %v", err)
	}
}

func TestEmbedderConfigErrorsAreInvalidConfig(t *testing.T) {
	cases := map[string]config.Embedder{
		"dimensions mismatch": {Kind: config.EmbedderKindLocal, Model: models.MiniLM.Repo, Dimensions: 512},
		"unknown model":       {Kind: config.EmbedderKindLocal, Model: "example/none"},
		"openai without dims": {Kind: config.EmbedderKindOpenAI, BaseURL: "https://api.example.com/v1", Model: "m"},
	}
	for name, emb := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Database = databases(t)["sqlite"](t)
			cfg.Models.CacheDir = t.TempDir()
			cfg.Embedders = map[string]config.Embedder{"e": emb}
			if _, err := engine.New(context.Background(), &cfg); !errors.Is(err, config.ErrInvalid) {
				t.Fatalf("engine.New = %v, want config.ErrInvalid", err)
			}
		})
	}
}

func TestFailedFileStillQueuesEmbeddingOfEarlierFiles(t *testing.T) {
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var n atomic.Int64
			e := open(t, stubConfig(db(t), "a"), &n)
			p := e.LocalPrincipal()
			files := []rag.IngestFile{birds[0], {Path: "bad.md", Content: []byte("---\nkey: [unclosed\n---\n\nbody\n")}}
			if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: files}); err == nil {
				t.Fatal("ingest of a malformed file succeeded")
			}
			if err := e.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			wantSearchable(t, e)
		})
	}
}

// shortEmbedder returns one vector fewer than it was asked for.
type shortEmbedder struct{ stub }

func (s shortEmbedder) EmbedDocuments(ctx context.Context, ts []string) ([][]float32, error) {
	out, err := s.stub.EmbedDocuments(ctx, ts)
	if len(out) > 0 {
		out = out[:len(out)-1]
	}
	return out, err
}

func TestEmbedderReturningTooFewVectorsFailsTheJob(t *testing.T) {
	cfg := stubConfig(config.Database{Driver: "sqlite", URL: "file:" + filepath.Join(t.TempDir(), "a.db")}, "a")
	e, err := engine.New(context.Background(), &cfg, engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) {
		return shortEmbedder{stub{model: c.Model, embedded: new(atomic.Int64)}}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	res, err := e.Ingest(context.Background(), e.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: birds, Wait: true})
	if err == nil {
		t.Fatal("ingest succeeded, want the embed job to fail")
	}
	if len(res.JobIDs) != 1 {
		t.Fatalf("job ids = %v, want one", res.JobIDs)
	}
	j, jerr := e.Job(context.Background(), e.LocalPrincipal(), res.JobIDs[0])
	if jerr != nil {
		t.Fatal(jerr)
	}
	// Permanent: failed at once, not retried or dead-lettered.
	if j.Status != rag.JobFailed || j.Attempts != 1 {
		t.Fatalf("job = %s after %d attempts, want %s after 1", j.Status, j.Attempts, rag.JobFailed)
	}
}

// searchHits ingests files into a fresh sqlite engine and returns the hits of a query.
func searchHits(t *testing.T, files []rag.IngestFile, req rag.SearchRequest) []rag.SearchHit {
	t.Helper()
	ctx := context.Background()
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	p := e.LocalPrincipal()
	if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: files, Wait: true}); err != nil {
		t.Fatal(err)
	}
	hits, err := e.Search(ctx, p, req)
	if err != nil {
		t.Fatal(err)
	}
	return hits
}

// searchPaths returns the hit paths of searchHits.
func searchPaths(t *testing.T, files []rag.IngestFile, req rag.SearchRequest) []string {
	t.Helper()
	var paths []string
	for _, h := range searchHits(t, files, req) {
		paths = append(paths, h.Path)
	}
	return paths
}

func TestSearchDedupsRepeatedChunks(t *testing.T) {
	boiler := []byte("# Legal\n\nCopyright notice zebra all rights reserved.\n")
	files := []rag.IngestFile{{Path: "a.md", Content: boiler}, {Path: "b.md", Content: boiler}, {Path: "c.md", Content: boiler}}
	if got := searchPaths(t, files, rag.SearchRequest{Query: "zebra copyright"}); len(got) != 1 {
		t.Fatalf("paths = %v, want the repeated chunk once", got)
	}
}

// One long document fills the top of both lists; the cap keeps it to 3 of 10
// slots and the candidate pool (bigger than limit) lets the other documents
// fill the rest.
func TestSearchCapsHitsPerDocumentFromAWidePool(t *testing.T) {
	var big strings.Builder
	for i := range 8 {
		fmt.Fprintf(&big, "## S%d\n\n%s\n\n", i, strings.Repeat("quartz ", 20+i)+fmt.Sprintf("variant%d", i))
	}
	files := []rag.IngestFile{{Path: "big.md", Content: []byte(big.String())}}
	for i := range 12 {
		files = append(files, rag.IngestFile{Path: fmt.Sprintf("d%02d.md", i), Content: fmt.Appendf(nil, "# D%d\n\nquartz unique%d\n", i, i)})
	}
	got := searchPaths(t, files, rag.SearchRequest{Query: "quartz", MaxPerDocument: 3})
	perDoc := map[string]int{}
	for _, p := range got {
		perDoc[p]++
	}
	if len(got) != 10 || perDoc["big.md"] > 3 {
		t.Fatalf("paths = %v, want 10 hits with at most 3 from big.md", got)
	}
}

func TestSearchClampsLimitToHundred(t *testing.T) {
	var files []rag.IngestFile
	for i := range 120 {
		files = append(files, rag.IngestFile{Path: fmt.Sprintf("d%03d.md", i), Content: fmt.Appendf(nil, "# D%d\n\nquartz unique%d\n", i, i)})
	}
	if got := searchPaths(t, files, rag.SearchRequest{Query: "quartz", Limit: 100000}); len(got) != 100 {
		t.Fatalf("hits = %d, want 100", len(got))
	}
}

// poisoned fails permanently any batch holding the word "poison".
type poisoned struct{ stub }

func (p poisoned) EmbedDocuments(ctx context.Context, ts []string) ([][]float32, error) {
	for _, t := range ts {
		if strings.Contains(t, "poison") {
			return nil, queue.Permanent(errors.New("rejected"))
		}
	}
	return p.stub.EmbedDocuments(ctx, ts)
}

func TestPermanentBatchFailureStillEmbedsTheOtherBatches(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	e, err := engine.New(ctx, &cfg, engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) {
		return poisoned{stub{model: c.Model, embedded: &n}}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	p := e.LocalPrincipal()
	var files []rag.IngestFile
	for i := range 300 { // two batches of embedBatch (256) chunk hashes
		files = append(files, rag.IngestFile{Path: fmt.Sprintf("d%03d.md", i), Content: []byte(fmt.Sprintf("# D%d\n\nText %d.\n", i, i))})
	}
	files[0].Content = []byte("# D0\n\npoison\n")
	if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: files, Wait: true}); err == nil {
		t.Fatal("ingest err = nil, want the batch failure")
	}
	wantReady := len(files) - 256 // the poisoned embedBatch (256) is skipped, every document outside it still embeds
	ready := 0
	for _, f := range files {
		if d, err := e.GetDocument(ctx, p, rag.DocRef{Collection: "docs", Path: f.Path}, rag.GetOptions{}); err == nil && d.Status == rag.DocReady {
			ready++
		}
	}
	if ready < wantReady || ready == len(files) {
		t.Fatalf("%d of %d documents ready, want the unpoisoned batch ready and the poisoned one not", ready, len(files))
	}
}

// Neighbours come in ordinal order with their own line ranges, stop at the
// document edges and are clamped to 3 on each side.
func TestSearchContextNeighbours(t *testing.T) {
	var doc strings.Builder
	for i := range 9 { // each paragraph is over markdown.DefaultMinTokens, so none merge
		fmt.Fprintf(&doc, "para%d %s\n\n", i, strings.Repeat("filler ", 30))
	}
	files := []rag.IngestFile{{Path: "a.md", Content: []byte(doc.String())}}
	for _, c := range []struct {
		query   string
		context int
		want    []int
	}{
		{"para4", 0, nil},
		{"para4", 1, []int{3, 5}},
		{"para0", 2, []int{1, 2}},
		{"para8", 1, []int{7}},
		{"para4", 9, []int{1, 2, 3, 5, 6, 7}},
	} {
		hits := searchHits(t, files, rag.SearchRequest{Query: c.query, Methods: []rag.SearchMethod{rag.SearchLexical}, Context: c.context})
		if len(hits) != 1 {
			t.Fatalf("%s: hits = %d, want 1", c.query, len(hits))
		}
		var got []int
		for _, n := range hits[0].Context {
			got = append(got, n.Ordinal)
			if n.StartLine == hits[0].Chunk.StartLine || !strings.Contains(n.Text, "filler") {
				t.Errorf("%s: neighbour %+v lacks its own range or text", c.query, n)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s context %d: neighbours %v, want %v", c.query, c.context, got, c.want)
		}
	}
}

func TestSearchQueriesFuseHitsOfEveryQuery(t *testing.T) {
	files := []rag.IngestFile{{Path: "a.md", Content: []byte("# A\n\nalpha apples\n")}, {Path: "b.md", Content: []byte("# B\n\nbeta bananas\n")}}
	got := searchPaths(t, files, rag.SearchRequest{Query: "apples", Queries: []string{"bananas"}, Methods: []rag.SearchMethod{rag.SearchLexical}})
	if len(got) != 2 {
		t.Fatalf("paths = %v, want both documents", got)
	}
}

func TestSearchHitsReportSimilarityAndLexicalMatch(t *testing.T) {
	files := []rag.IngestFile{{Path: "a.md", Content: []byte("# A\n\nalpha apples\n")}}
	for name, want := range map[string][2]bool{"vector+lexical": {true, true}, "lexical": {false, true}, "vector": {true, false}} {
		var ms []rag.SearchMethod
		for _, m := range strings.Split(name, "+") {
			ms = append(ms, rag.SearchMethod(m))
		}
		hits := searchHits(t, files, rag.SearchRequest{Query: "apples", Methods: ms})
		if len(hits) != 1 || (hits[0].Similarity != 0) != want[0] || hits[0].LexicalMatched != want[1] {
			t.Fatalf("%s: hits = %+v, want similarity set %v and lexical_matched %v", name, hits, want[0], want[1])
		}
	}
}

func TestIngestWithLinkCreatesEdge(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	p := e.LocalPrincipal()
	a, b := rag.DocRef{Collection: "docs", Path: "a.md"}, rag.DocRef{Collection: "docs", Path: "b.md"}
	if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{{Path: "b.md", Content: []byte("# B\n\nbeta\n")}}}); err != nil {
		t.Fatal(err)
	}
	fa := rag.IngestFile{Path: "a.md", Content: []byte("# A\n\nalpha\n"), Links: []rag.Link{{To: b}}}
	// Linking is repeated with unchanged content: the edge is idempotent.
	for range 2 {
		if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{fa}}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := e.Links(ctx, p, b)
	if err != nil || len(got) != 1 || got[0].From != a || got[0].To != b || got[0].Relation != rag.RelationRelatesTo || got[0].Origin != "ingest" {
		t.Fatalf("Links(b) = %+v, %v; want one ingest relates_to a -> b", got, err)
	}

	if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{{Path: "gone.md", Content: []byte("# Gone\n")}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.DeleteDocument(ctx, p, rag.DocRef{Collection: "docs", Path: "gone.md"}); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"missing.md", "gone.md"} {
		bad := rag.IngestFile{Path: "c.md", Content: []byte("# C\n"), Links: []rag.Link{{To: rag.DocRef{Collection: "docs", Path: target}}}}
		if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{bad}}); !errors.Is(err, rag.ErrNotFound) {
			t.Fatalf("target %s: err = %v, want ErrNotFound", target, err)
		}
		if _, err := e.GetDocument(ctx, p, rag.DocRef{Collection: "docs", Path: "c.md"}, rag.GetOptions{}); !errors.Is(err, rag.ErrNotFound) {
			t.Fatalf("c.md written despite the failed link to %s: %v", target, err)
		}
	}
}

func TestIngestSelfLinkIsInvalid(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	p := e.LocalPrincipal()
	self := rag.DocRef{Collection: "docs", Path: "s.md"}
	f := rag.IngestFile{Path: "s.md", Content: []byte("# S\n"), Links: []rag.Link{{To: self}}}
	if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{f}}); !errors.Is(err, rag.ErrInvalid) {
		t.Fatalf("self link: err = %v, want ErrInvalid", err)
	}
	if _, err := e.GetDocument(ctx, p, self, rag.GetOptions{}); !errors.Is(err, rag.ErrNotFound) {
		t.Fatalf("s.md written despite the self link: %v", err)
	}
}

func TestGraphLimitIsClamped(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	p := e.LocalPrincipal()
	hub := rag.DocRef{Collection: "docs", Path: "hub.md"}
	if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{{Path: "hub.md", Content: []byte("# Hub\n")}}}); err != nil {
		t.Fatal(err)
	}
	for i := range 60 {
		f := rag.IngestFile{Path: fmt.Sprintf("n%02d.md", i), Content: []byte("# N\n"), Links: []rag.Link{{To: hub}}}
		if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{f}}); err != nil {
			t.Fatal(err)
		}
	}
	for limit, want := range map[int]int{0: 50, -3: 50, 5: 5, 1000: 61} {
		g, err := e.Graph(ctx, p, rag.GraphRequest{Limit: limit})
		if err != nil || len(g.Nodes) != want || g.Nodes[0].Path != "hub.md" || g.Nodes[0].Degree != 60 {
			t.Fatalf("limit %d: %d nodes, %v; want %d with hub.md first at degree 60", limit, len(g.Nodes), err, want)
		}
	}
}

func TestGraphMethodSurfacesLinkedNeighbour(t *testing.T) {
	ref := func(c, p string) rag.DocRef { return rag.DocRef{Collection: c, Path: p} }
	a, b, secret, other := ref("docs", "a.md"), ref("docs", "b.md"), ref("docs", "secret/s.md"), ref("other", "o.md")
	graph := []rag.SearchMethod{rag.SearchGraph}
	cases := []struct {
		name        string
		methods     []rag.SearchMethod
		collections []string
		from, to    rag.DocRef
		neighbour   rag.DocRef
		wantHit     bool // neighbour is a hit
		wantLinked  bool // neighbour is in some hit's links
		wantGraph   bool // neighbour hit has GraphMatched
	}{
		{"all", nil, nil, a, b, b, true, true, true},
		{"graph only", graph, nil, a, b, b, true, true, true},
		{"reverse edge", graph, nil, b, a, b, true, true, true},
		{"lexical only", []rag.SearchMethod{rag.SearchLexical}, nil, a, b, b, false, true, false},
		{"unreadable neighbour", nil, nil, a, secret, secret, false, false, false},
		{"outside the requested collections", nil, []string{"docs"}, a, other, other, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			var n atomic.Int64
			cfg := stubConfig(databases(t)["sqlite"](t), "a")
			cfg.Collections = append(cfg.Collections, config.Collection{Name: "other", Embedder: "e"})
			cfg.Access.Rules = append([]config.AccessRule{{Collection: "docs", Path: "secret/**", Read: []string{"x"}, Write: []string{"w"}}}, cfg.Access.Rules...)
			e := open(t, cfg, &n)
			p := e.LocalPrincipal()
			for col, files := range map[string][]rag.IngestFile{
				"docs": {
					{Path: "a.md", Content: []byte("# A\n\nalpha apples\n")},
					{Path: "b.md", Content: []byte("# B\n\nunrelated words only\n")},
					{Path: "secret/s.md", Content: []byte("# S\n\nunrelated words only\n")},
				},
				"other": {{Path: "o.md", Content: []byte("# O\n\nunrelated words only\n")}},
			} {
				if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: col, Files: files, Wait: true}); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.Link(ctx, p, rag.Link{From: c.from, To: c.to, Relation: rag.RelationBuildsOn}); err != nil {
				t.Fatal(err)
			}
			reader := rag.Principal{Subject: "r", TenantID: "default", Groups: []string{"r"}}
			hits, err := e.Search(ctx, reader, rag.SearchRequest{Query: "apples", Methods: c.methods, Collections: c.collections})
			if err != nil {
				t.Fatal(err)
			}
			var got *rag.SearchHit
			linked := false
			for i, h := range hits {
				if c.methods != nil && !slices.Contains(c.methods, rag.SearchGraph) && h.GraphMatched {
					t.Fatalf("hit %+v has GraphMatched without a graph request", h)
				}
				if (rag.DocRef{Collection: h.Collection, Path: h.Path}) == c.neighbour {
					got = &hits[i]
				}
				for _, l := range h.Links {
					linked = linked || l.From == c.neighbour || l.To == c.neighbour
				}
			}
			if (got != nil) != c.wantHit {
				t.Fatalf("hits = %+v, neighbour %v is a hit: %v, want %v", hits, c.neighbour, got != nil, c.wantHit)
			}
			if linked != c.wantLinked {
				t.Fatalf("hits = %+v, neighbour %v in links: %v, want %v", hits, c.neighbour, linked, c.wantLinked)
			}
			if got != nil && got.GraphMatched != c.wantGraph {
				t.Fatalf("neighbour hit = %+v, GraphMatched = %v, want %v", got, got.GraphMatched, c.wantGraph)
			}
			if got != nil && (len(got.Links) != 1 || got.Similarity != 0 && len(c.methods) == 1) {
				t.Fatalf("neighbour hit = %+v, want its one link and no similarity for graph only", got)
			}
		})
	}
}

func TestSimilarPairsCloseReadableDocumentsOnce(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	cfg.Access.Rules = append([]config.AccessRule{{Collection: "docs", Path: "secret/**", Read: []string{"x"}, Write: []string{"w"}}}, cfg.Access.Rules...)
	e := open(t, cfg, &n)
	files := []rag.IngestFile{
		{Path: "a.md", Content: []byte("# Fruit\n\nalpha apples pears grapes melons\n")},
		{Path: "b.md", Content: []byte("# Fruit\n\nalpha apples pears grapes kiwis\n")},
		{Path: "c.md", Content: []byte("# Physics\n\nzebra quantum violin tensor orbit\n")},
		{Path: "secret/s.md", Content: []byte("# Fruit\n\nalpha apples pears grapes melons\n")},
	}
	if _, err := e.Ingest(ctx, e.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: files, Wait: true}); err != nil {
		t.Fatal(err)
	}
	var docs []rag.DocRef
	for _, f := range files {
		docs = append(docs, rag.DocRef{Collection: "docs", Path: f.Path})
	}
	docs = append(docs, rag.DocRef{Collection: "docs", Path: "missing.md"}, rag.DocRef{Collection: "nope", Path: "a.md"})
	reader := rag.Principal{Subject: "r", TenantID: "default", Groups: []string{"r"}}
	got, err := e.Similar(ctx, reader, rag.SimilarRequest{Docs: docs, Min: 0.6})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].From.Path != "a.md" || got[0].To.Path != "b.md" || got[0].Score < 0.6 || got[0].Score > 1 {
		t.Fatalf("similar = %+v, want only a.md-b.md", got)
	}
	if _, err := e.Similar(ctx, reader, rag.SimilarRequest{Docs: make([]rag.DocRef, 201)}); !errors.Is(err, rag.ErrInvalid) {
		t.Errorf("201 docs: err = %v, want ErrInvalid", err)
	}
}

// section is a heading and a paragraph of one repeated word, so its stub
// vector is that word's, long enough to stay a chunk of its own.
func section(word string) string {
	return "## " + word + "\n\n" + strings.Repeat(word+" ", 60) + "\n\n"
}

func TestSimilarUsesTheBestPairOfParts(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	doc := func(path string, words ...string) rag.IngestFile {
		var b strings.Builder
		for _, w := range words {
			b.WriteString(section(w))
		}
		return rag.IngestFile{Path: path, Content: []byte(b.String())}
	}
	files := []rag.IngestFile{
		doc("a.md", "shared", "apple", "pear", "grape", "melon"),
		doc("b.md", "shared", "zebra", "otter", "heron", "lynx"),
		doc("c.md", "quark"),
	}
	if _, err := e.Ingest(ctx, e.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: files, Wait: true}); err != nil {
		t.Fatal(err)
	}
	docs := []rag.DocRef{{Collection: "docs", Path: "a.md"}, {Collection: "docs", Path: "b.md"}, {Collection: "docs", Path: "c.md"}}
	got, err := e.Similar(ctx, e.LocalPrincipal(), rag.SimilarRequest{Docs: docs, Min: 0.6})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].From.Path != "a.md" || got[0].To.Path != "b.md" || got[0].Score < 0.99 || got[0].Score > 1 {
		t.Fatalf("similar = %+v, want only a.md-b.md at 0.99 or more", got)
	}
}

func TestConfigCollectionsExistInEveryDeclaredTenant(t *testing.T) {
	var n atomic.Int64
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	cfg.Collections = []config.Collection{{Name: "sdd", Embedder: "e"}, {Name: "research", Embedder: "e"}}
	cfg.Tenancy.Tenants = []config.TenantConfig{{Name: "default"}, {Name: "p1"}}
	e := open(t, cfg, &n)
	cols, err := e.ListCollections(context.Background(), rag.Principal{TenantID: "p1", Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range cols {
		names = append(names, c.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"research", "sdd"}) {
		t.Fatalf("tenant p1 collections = %v", names)
	}
}

func TestSetTenantsCreatesConfiguredCollectionsForANewTenant(t *testing.T) {
	var n atomic.Int64
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	cfg.Collections = []config.Collection{{Name: "sdd", Embedder: "e"}, {Name: "research", Embedder: "e"}}
	e := open(t, cfg, &n)
	ctx := context.Background()
	if err := e.SetTenants(ctx, []config.TenantConfig{{Name: "p2", Groups: []string{"g"}}}); err != nil {
		t.Fatal(err)
	}
	cols, err := e.ListCollections(ctx, rag.Principal{TenantID: "p2", Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range cols {
		names = append(names, c.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"research", "sdd"}) {
		t.Fatalf("tenant p2 collections = %v", names)
	}
}

// slowKNN answers no vector query until its context ends, once on is set.
type slowKNN struct {
	store.Store
	on atomic.Bool
}

func (s *slowKNN) KNN(ctx context.Context, p rag.Principal, q store.VectorQuery) ([]store.VectorHit, error) {
	if s.on.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.Store.KNN(ctx, p, q)
}

func TestSearchOverItsTimeoutKeepsTheFinishedLists(t *testing.T) {
	const timeout = 500 * time.Millisecond
	ctx := context.Background()
	var n atomic.Int64
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	cfg.Search.Timeout = timeout
	slow := &slowKNN{}
	e, err := engine.New(ctx, &cfg, engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) {
		return stub{model: c.Model, embedded: &n}, nil
	}), engine.WithStoreWrapper(func(s store.Store) store.Store { slow.Store = s; return slow }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	p := e.LocalPrincipal()
	if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	slow.on.Store(true)

	for name, tc := range map[string]struct {
		methods []rag.SearchMethod
		note    string
		err     error
	}{
		"other passes finished": {note: rag.SearchTimeoutNote(timeout, []rag.SearchMethod{rag.SearchVector, rag.SearchGraph})},
		"nothing finished":      {methods: []rag.SearchMethod{rag.SearchVector}, err: context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			var note string
			hits, err := e.Search(ctx, p, rag.SearchRequest{Query: "purr", Methods: tc.methods, Note: &note})
			if !errors.Is(err, tc.err) || note != tc.note {
				t.Fatalf("note %q, err %v; want note %q, err %v", note, err, tc.note, tc.err)
			}
			if tc.err == nil && (len(hits) == 0 || hits[0].Path != "cats.md" || !hits[0].LexicalMatched) {
				t.Fatalf("hits = %+v, want the lexical hit", hits)
			}
		})
	}
}

// heldLexical holds the first lexical query until release is closed.
type heldLexical struct {
	store.Store
	taken         atomic.Bool
	held, release chan struct{}
}

func (s *heldLexical) Lexical(ctx context.Context, p rag.Principal, q store.LexicalQuery) ([]store.LexicalHit, error) {
	if s.taken.CompareAndSwap(false, true) {
		close(s.held)
		<-s.release
	}
	return s.Store.Lexical(ctx, p, q)
}

func TestSearchIsLimitedPerCaller(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	cfg.Search = config.Search{Timeout: 500 * time.Millisecond, MaxPerCaller: 1}
	slow := &heldLexical{held: make(chan struct{}), release: make(chan struct{})}
	e, err := engine.New(ctx, &cfg, engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) {
		return stub{model: c.Model, embedded: &n}, nil
	}), engine.WithStoreWrapper(func(s store.Store) store.Store { slow.Store = s; return slow }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	a := e.LocalPrincipal()
	b := rag.Principal{Subject: "b", TenantID: a.TenantID, Groups: []string{"r"}}
	req := rag.SearchRequest{Query: "purr", Methods: []rag.SearchMethod{rag.SearchLexical}}

	first := make(chan struct{})
	go func() {
		defer close(first)
		_, _ = e.Search(ctx, a, req) // only holds the slot
	}()
	defer func() { close(slow.release); <-first }()
	<-slow.held

	if _, err := e.Search(ctx, a, req); !errors.Is(err, rag.ErrBusy) {
		t.Fatalf("second search of the same caller = %v, want ErrBusy", err)
	}
	if _, err := e.Search(ctx, b, req); err != nil {
		t.Fatalf("search of another caller: %v", err)
	}
}
