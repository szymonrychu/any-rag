package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/client"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// echoFailEmbedder fails every document batch with an error naming its
// input, the way a provider error can echo what it was sent.
type echoFailEmbedder struct{ slowEmbedder }

func (echoFailEmbedder) EmbedDocuments(_ context.Context, ts []string) ([][]float32, error) {
	return nil, errors.New("embedder rejected: " + strings.Join(ts, " | "))
}

func TestJobsAreScopedToReadableCollections(t *testing.T) {
	cfg := config.Default()
	cfg.Database = config.Database{Driver: "sqlite", URL: "file:" + filepath.Join(t.TempDir(), "a.db")}
	cfg.Embedders = map[string]config.Embedder{"e": {Kind: config.EmbedderKindLocal, Model: "m"}}
	cfg.Collections = []config.Collection{{Name: "pub", Embedder: "e"}, {Name: "secret", Embedder: "e"}}
	cfg.Access.Admins = []string{"admins"}
	cfg.Access.Rules = []config.AccessRule{
		{Collection: "pub", Path: "**", Read: []string{"staff"}, Write: []string{"w"}},
		{Collection: "secret", Path: "**", Read: []string{"board"}, Write: []string{"w"}},
	}
	e, err := engine.New(context.Background(), &cfg, engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) {
		return echoFailEmbedder{}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = e.Run(ctx, 1); close(done) }()
	t.Cleanup(func() { cancel(); <-done; _ = e.Close() })

	tenant := e.LocalPrincipal().TenantID
	as := func(groups string) rag.Principal {
		return e.Resolve(rag.Principal{Subject: groups, TenantID: tenant, Groups: strings.Fields(groups)})
	}
	ts := newTestServer(t, e, func(r *http.Request) (rag.Principal, error) { return as(r.Header.Get("X-Groups")), nil })
	get := func(groups, path string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest("GET", ts.URL+"/api/v1"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Groups", groups)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}

	jobs := map[string]rag.JobID{}
	for _, col := range []string{"pub", "secret"} {
		res, err := e.Ingest(context.Background(), as("w admins"), rag.IngestRequest{Collection: col,
			Files: []rag.IngestFile{{Path: col + "-plans/q3.md", Content: []byte("# Q3\n\nThe " + col + " merger plan.\n")}}})
		if err != nil || len(res.JobIDs) != 1 {
			t.Fatalf("ingest %s: %+v, %v", col, res, err)
		}
		jobs[col] = res.JobIDs[0]
	}
	deadline := time.Now().Add(30 * time.Second)
	for _, id := range jobs {
		for {
			j, err := e.Job(context.Background(), as("admins"), id)
			if err != nil {
				t.Fatal(err)
			}
			if j.LastError != "" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("job %s never failed: %+v", id, j)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	for _, tc := range []struct {
		name, groups string
		visible      []string
	}{
		{"pub reader", "staff", []string{"pub"}},
		{"writer without read", "w", nil},
		{"admin", "admins", []string{"pub", "secret"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := get(tc.groups, "/jobs")
			wantStatus(t, code, body, http.StatusOK)
			var listed []rag.Job
			if err := json.Unmarshal(body, &listed); err != nil {
				t.Fatal(err)
			}
			sawGC := false
			for _, j := range listed {
				sawGC = sawGC || j.Kind == rag.JobGCTombstones
			}
			if admin := tc.groups == "admins"; sawGC != admin {
				t.Errorf("tenant gc_tombstones job listed = %v, want %v (admins only)", sawGC, admin)
			}
			for col, id := range jobs {
				want := false
				for _, v := range tc.visible {
					want = want || v == col
				}
				found := false
				for _, j := range listed {
					found = found || j.ID == id
				}
				if found != want {
					t.Errorf("job of %s listed = %v, want %v; body %s", col, found, want, body)
				}
				if !want && strings.Contains(string(body), col+" merger") {
					t.Errorf("listing leaks the error of %s: %s", col, body)
				}
				code, body := get(tc.groups, "/jobs/"+string(id))
				switch {
				case want:
					wantStatus(t, code, body, http.StatusOK)
					if !strings.Contains(string(body), col+" merger") {
						t.Errorf("visible job of %s lacks its error: %s", col, body)
					}
				default:
					wantStatus(t, code, body, http.StatusNotFound)
				}
			}
		})
	}
}

// A principal that may write a collection but not read it still sees the
// ingest job it submitted, so a remote ingest --wait completes; another
// non-reader of the collection still gets 404 for that job.
func TestWriterWithoutReadWaitsForItsOwnIngestRemotely(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	tenant := e.LocalPrincipal().TenantID
	ts := newTestServer(t, e, func(r *http.Request) (rag.Principal, error) {
		sub := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		return e.Resolve(rag.Principal{Subject: sub, TenantID: tenant, Groups: []string{"w"}}), nil
	})
	remote := func(token string) *client.Service {
		s, err := client.New(ts.URL, token, client.WithPollInterval(5*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := remote("writer").Ingest(ctx, rag.Principal{}, rag.IngestRequest{Collection: "docs", Wait: true,
		Files: []rag.IngestFile{{Path: "a.md", Content: []byte("# A\n\nWrite only.\n")}}})
	if err != nil || len(res.JobIDs) != 1 {
		t.Fatalf("remote ingest --wait as a write-only principal: %+v, %v", res, err)
	}
	if _, err := remote("intruder").Job(ctx, rag.Principal{}, res.JobIDs[0]); !errors.Is(err, rag.ErrNotFound) {
		t.Errorf("another non-reader got the job: %v, want not found", err)
	}
}
