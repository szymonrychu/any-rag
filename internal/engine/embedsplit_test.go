package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
// refuses every request while down is above zero. rejectAll drops everything
// but the probe.
type fragile struct {
	stub
	*faults
}

type faults struct {
	down      atomic.Int64
	healed    atomic.Bool // poison is served like any text
	rejectAll atomic.Bool
	outage    int64 // requests refused after each poisoned one
	mu        sync.Mutex
	poisoned  []int // sizes of the requests that held poison
	hook      func(ts []string) error
}

func (f fragile) EmbedDocuments(ctx context.Context, ts []string) ([][]float32, error) {
	if f.down.Add(-1) >= 0 {
		return nil, syscall.ECONNREFUSED
	}
	if f.hook != nil {
		if err := f.hook(ts); err != nil {
			return nil, err
		}
	}
	for _, t := range ts {
		if f.rejectAll.Load() && t != "ping" {
			return nil, syscall.ECONNRESET
		}
		if strings.Contains(t, "poison") && !f.healed.Load() {
			f.mu.Lock()
			f.poisoned = append(f.poisoned, len(ts))
			f.mu.Unlock()
			f.down.Store(f.outage)
			return nil, syscall.ECONNRESET
		}
	}
	return f.stub.EmbedDocuments(ctx, ts)
}

func openFragileConfig(t *testing.T, cfg config.Config, f *faults) *engine.Engine {
	t.Helper()
	var n atomic.Int64
	e, err := engine.New(context.Background(), &cfg,
		engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) {
			return fragile{stub: stub{model: c.Model, embedded: &n}, faults: f}, nil
		}),
		engine.WithProbeSleep(func(context.Context, time.Duration) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func openFragile(t *testing.T, db config.Database, f *faults) *engine.Engine {
	t.Helper()
	return openFragileConfig(t, stubConfig(db, "a"), f)
}

var bad = rag.IngestFile{Path: "bad.md", Content: []byte("# Bad\n\npoison\n")}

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
			e := openFragile(t, db(t), &faults{})
			p := e.LocalPrincipal()
			files := append([]rag.IngestFile{bad}, corpus...)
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
		"it needs minutes to come back":     {down: 14, job: rag.JobDone, docs: rag.DocReady},
		"it stays down":                     {down: 1000, job: rag.JobQueued, docs: rag.DocPending},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := &faults{}
			f.down.Store(c.down)
			e := openFragile(t, databases(t)["sqlite"](t), f)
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

// drainOnce runs the due jobs and returns the state of job id.
func drainOnce(t *testing.T, e *engine.Engine, id rag.JobID) rag.Job {
	t.Helper()
	ctx := context.Background()
	if err := e.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	j, err := e.Job(ctx, e.LocalPrincipal(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// Parallel jobs share one embedder: while another request is in flight it may
// be that request that breaks it, so a suspect chunk is retried alone.
func TestASuspectChunkIsRetriedAlone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	release, busy := make(chan struct{}), make(chan struct{})
	f := &faults{}
	f.hook = func(ts []string) error {
		if strings.Contains(ts[0], "purr") { // the other job's long request
			close(busy)
			<-release
		}
		if strings.Contains(ts[0], "poison") {
			<-busy // the suspect is first sent beside it
		}
		return nil
	}
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	cfg.Collections = append(cfg.Collections, config.Collection{Name: "more", Embedder: "e"})
	e := openFragileConfig(t, cfg, f)
	p := e.LocalPrincipal()
	for col, files := range map[string][]rag.IngestFile{"docs": {bad}, "more": corpus[:1]} {
		if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: col, Files: files}); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = e.Run(ctx, 2) }()
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() { unblock(); cancel(); <-done })
	sent := func() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.poisoned) }
	status := func() rag.DocStatus {
		d, err := e.GetDocument(ctx, p, rag.DocRef{Collection: "docs", Path: "bad.md"}, rag.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return d.Status
	}
	<-busy
	time.Sleep(300 * time.Millisecond)
	if n := sent(); n != 1 {
		t.Fatalf("the suspect chunk was sent %d times beside another request, want 1", n)
	}
	unblock()
	for deadline := time.Now().Add(10 * time.Second); status() != rag.DocFailed; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("status %s, want failed", status())
		}
	}
}

// Small probes pass but no real text does: after a few chunks in a row the job
// stops trusting the embedder and retries later.
func TestAnEmbedderThatRejectsEverythingFailsNoDocument(t *testing.T) {
	ctx := context.Background()
	f := &faults{}
	f.rejectAll.Store(true)
	e := openFragile(t, databases(t)["sqlite"](t), f)
	var files []rag.IngestFile
	want := map[string]rag.DocStatus{}
	for i := range 20 {
		path := fmt.Sprintf("d%d.md", i)
		files = append(files, rag.IngestFile{Path: path, Content: []byte(fmt.Sprintf("# D%d\n\nText %d.\n", i, i))})
		want[path] = rag.DocPending
	}
	res, err := e.Ingest(ctx, e.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: files})
	if err != nil {
		t.Fatal(err)
	}
	if j := drainOnce(t, e, res.JobIDs[0]); j.Status != rag.JobQueued {
		t.Fatalf("job = %+v, want queued", j)
	}
	wantStatus(t, e, want)
}

// A job that gave up waiting narrows the batch it already knows to be bad
// instead of sending it whole again.
func TestARetriedJobKeepsWhatItLearned(t *testing.T) {
	ctx := context.Background()
	f := &faults{outage: 1000}
	e := openFragile(t, databases(t)["sqlite"](t), f)
	files := []rag.IngestFile{bad}
	for i := range 7 {
		files = append(files, rag.IngestFile{Path: fmt.Sprintf("d%d.md", i), Content: []byte(fmt.Sprintf("# D%d\n\nText %d.\n", i, i))})
	}
	res, err := e.Ingest(ctx, e.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: files})
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, e, res.JobIDs[0])
	f.down.Store(0)
	time.Sleep(1500 * time.Millisecond) // the queue's first retry delay
	drainOnce(t, e, res.JobIDs[0])
	if len(f.poisoned) < 2 || f.poisoned[0] != 8 || f.poisoned[1] >= 8 {
		t.Fatalf("poisoned request sizes = %v, want 8 then narrower", f.poisoned)
	}
}

// Ingest and sync of the same content try a failed document again.
func TestIdenticalContentRetriesAFailedDocument(t *testing.T) {
	ref := rag.DocRef{Collection: "docs", Path: "bad.md"}
	for name, again := range map[string]func(e *engine.Engine) error{
		"ingest": func(e *engine.Engine) error {
			_, err := e.Ingest(context.Background(), e.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{bad}, Wait: true})
			return err
		},
		"sync": func(e *engine.Engine) error {
			_, err := e.Apply(context.Background(), e.LocalPrincipal(), io.NopCloser(bytes.NewReader(exportAll(t, e))),
				rag.ApplyOptions{Collection: "docs", Wait: true})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := &faults{}
			e := openFragile(t, databases(t)["sqlite"](t), f)
			p := e.LocalPrincipal()
			if _, err := e.Ingest(context.Background(), p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{bad}, Wait: true}); err == nil {
				t.Fatal("ingest err = nil, want the failed chunk")
			}
			f.healed.Store(true)
			if err := again(e); err != nil {
				t.Fatal(err)
			}
			wantStatus(t, e, map[string]rag.DocStatus{ref.Path: rag.DocReady})
		})
	}
}

// The error of a job that waited out an outage names no endpoint.
func TestTheJobErrorOfAnOutageNamesNoEndpoint(t *testing.T) {
	ctx := context.Background()
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	noWait := func(context.Context, time.Duration) error { return nil }
	e, err := engine.New(ctx, &cfg, engine.WithProbeSleep(noWait), engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) {
		return embed.NewOpenAI(config.Embedder{BaseURL: "http://llm.example.com/v1", Model: "m", Dimensions: 2},
			embed.WithHTTPClient(&http.Client{Transport: refusing{}}), embed.WithSleep(noWait))
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	res, err := e.Ingest(ctx, e.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: corpus})
	if err != nil {
		t.Fatal(err)
	}
	if j := drainOnce(t, e, res.JobIDs[0]); j.LastError != "connection failed" {
		t.Fatalf("job error = %q, want the cause alone", j.LastError)
	}
}

type refusing struct{}

func (refusing) RoundTrip(*http.Request) (*http.Response, error) { return nil, syscall.ECONNREFUSED }

// Many breaking chunks with no success between are marked once the embedder
// takes an ordinary text.
func TestManyBreakingChunksInARowAreMarked(t *testing.T) {
	ctx := context.Background()
	e := openFragile(t, databases(t)["sqlite"](t), &faults{})
	var files []rag.IngestFile
	want := map[string]rag.DocStatus{}
	for i := range 6 {
		path := fmt.Sprintf("bad%d.md", i)
		files = append(files, rag.IngestFile{Path: path, Content: []byte(fmt.Sprintf("# B%d\n\npoison %d\n", i, i))})
		want[path] = rag.DocFailed
	}
	res, err := e.Ingest(ctx, e.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: files})
	if err != nil {
		t.Fatal(err)
	}
	if j := drainOnce(t, e, res.JobIDs[0]); j.Status != rag.JobFailed {
		t.Fatalf("job = %+v, want failed", j)
	}
	wantStatus(t, e, want)
}

// shortEmbedder is an OpenAI endpoint that refuses, for its length, a request
// with an input over shortLimit bytes or holding "poison".
const shortLimit = 600

func openShortEmbedder(t *testing.T, db config.Database, waits *atomic.Int64) (*engine.Engine, func() int) {
	t.Helper()
	var mu sync.Mutex
	longest := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		for _, in := range req.Input {
			if len(in) > shortLimit || strings.Contains(in, "poison") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"type":"exceed_context_size_error"}}`)
				return
			}
		}
		var data []map[string]any
		for i, in := range req.Input {
			mu.Lock()
			longest = max(longest, len(in))
			mu.Unlock()
			data = append(data, map[string]any{"index": i, "embedding": vector(in)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	cfg := stubConfig(db, "a")
	cfg.Embedders["e"] = config.Embedder{Kind: config.EmbedderKindOpenAI, BaseURL: srv.URL, Model: "m", Dimensions: stubDims, MaxTokens: 8000}
	e, err := engine.New(context.Background(), &cfg, engine.WithProbeSleep(func(context.Context, time.Duration) error {
		waits.Add(1)
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e, func() int { mu.Lock(); defer mu.Unlock(); return longest }
}

func TestATextRefusedForItsLengthIsCutSmaller(t *testing.T) {
	long := strings.Repeat("word ", 1000)
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			var waits atomic.Int64
			e, longest := openShortEmbedder(t, db(t), &waits)
			files := append([]rag.IngestFile{{Path: "long.md", Content: []byte(long + "\n")}}, corpus...)
			if _, err := e.Ingest(context.Background(), e.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: files, Wait: true}); err != nil {
				t.Fatal(err)
			}
			wantStatus(t, e, map[string]rag.DocStatus{"long.md": rag.DocReady, "cats.md": rag.DocReady, "dogs.md": rag.DocReady})
			// The windows of the long chunk, as the sync export carries them.
			windows := map[string][]struct{ Start, End int }{}
			for _, line := range bytes.Split(bytes.TrimSpace(exportAll(t, e)), []byte("\n")) {
				var r struct {
					Type  string `json:"type"`
					Hash  string `json:"chunk_hash"`
					Start int    `json:"start_byte"`
					End   int    `json:"end_byte"`
				}
				if err := json.Unmarshal(line, &r); err != nil {
					t.Fatal(err)
				}
				if r.Type == "embedding" {
					windows[r.Hash] = append(windows[r.Hash], struct{ Start, End int }{r.Start, r.End})
				}
			}
			split, covered := 0, 0
			for _, ws := range windows {
				if len(ws) == 1 {
					continue
				}
				split++
				for _, w := range ws {
					if w.Start > covered+1 {
						t.Fatalf("gap before %d: %v", w.Start, ws)
					}
					covered = max(covered, w.End)
				}
			}
			if split != 1 || covered < len(long)-1 {
				t.Fatalf("split chunks = %d covering %d bytes of %d: %v", split, covered, len(long), windows)
			}
			if n := longest(); n > shortLimit {
				t.Errorf("accepted an input of %d bytes", n)
			}
			if n := waits.Load(); n != 0 {
				t.Errorf("probe slept %d times, want none", n)
			}
		})
	}
}

func TestATextRefusedAtEverySizeFails(t *testing.T) {
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			var waits atomic.Int64
			e, _ := openShortEmbedder(t, db(t), &waits)
			p := e.LocalPrincipal()
			if _, err := e.Ingest(context.Background(), p, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
				t.Fatal(err)
			}
			// Alone in its job, so an ordinary text has to vouch for the embedder.
			poison := rag.IngestFile{Path: "bad.md", Content: []byte(strings.Repeat("poison ", 300) + "\n")}
			if _, err := e.Ingest(context.Background(), p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{poison}, Wait: true}); err == nil {
				t.Fatal("ingest err = nil, want the failed chunk")
			}
			wantStatus(t, e, map[string]rag.DocStatus{"bad.md": rag.DocFailed, "cats.md": rag.DocReady, "dogs.md": rag.DocReady})
		})
	}
}
