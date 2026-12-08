package api_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/client"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// metaFixture serves an engine as principals chosen by the X-Groups header
// and returns a remote client (sending groups "w r") next to the engine.
func metaFixture(t *testing.T) (context.Context, rag.Service, rag.Principal, string) {
	t.Helper()
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	tenant := e.LocalPrincipal().TenantID
	ts := newTestServer(t, e, func(r *http.Request) (rag.Principal, error) {
		return e.Resolve(rag.Principal{Subject: "u", TenantID: tenant, Groups: strings.Fields(r.Header.Get("X-Groups"))}), nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	p := e.Resolve(rag.Principal{Subject: "u", TenantID: tenant, Groups: []string{"w", "r"}})
	return ctx, e, p, ts.URL
}

func remote(t *testing.T, base, groups string) rag.Service {
	t.Helper()
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("X-Groups", groups)
		return http.DefaultTransport.RoundTrip(r)
	})}
	svc, err := client.New(base, "", client.WithPollInterval(5*time.Millisecond), client.WithHTTPClient(hc))
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestRemoteMetaRoundTripEqualsLocal(t *testing.T) {
	ctx, local, p, base := metaFixture(t)
	rem := remote(t, base, "w r")
	a, b := rag.DocRef{Collection: "docs", Path: "dir/a.md"}, rag.DocRef{Collection: "docs", Path: "b.md"}
	files := []rag.IngestFile{
		{Path: a.Path, Content: []byte("# A\n\nalpha\n"), Meta: map[string]string{"topic": "x y"}, InternalMeta: map[string]string{"task-uid": "u/1"}},
		{Path: b.Path, Content: []byte("# B\n\nbeta\n")},
	}
	if _, err := rem.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: files, Wait: true}); err != nil {
		t.Fatal(err)
	}
	d, err := rem.SetMeta(ctx, p, rag.MetaChange{Ref: b, Set: map[string]string{"topic": "x y", "k": "v"}, Unset: []string{"nope"}})
	if err != nil || !maps.Equal(d.Meta, map[string]string{"topic": "x y", "k": "v"}) {
		t.Fatalf("SetMeta = %+v, %v", d, err)
	}
	if _, err := rem.SetMeta(ctx, p, rag.MetaChange{Ref: b, Set: map[string]string{"task-uid": "u/2"}, Internal: true}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		q    rag.MetaQuery
		want int
	}{
		{"key", rag.MetaQuery{Key: "topic"}, 2},
		{"key and value with space", rag.MetaQuery{Key: "topic", Value: ptr("x y")}, 2},
		{"value with slash", rag.MetaQuery{Key: "task-uid", Internal: true, Value: ptr("u/1")}, 1},
		{"internal key", rag.MetaQuery{Key: "task-uid", Internal: true}, 2},
		{"public scope does not see internal", rag.MetaQuery{Key: "task-uid"}, 0},
		{"no match", rag.MetaQuery{Key: "topic", Value: ptr("zzz")}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := rem.FindByMeta(ctx, p, tc.q)
			want, lerr := local.FindByMeta(ctx, p, tc.q)
			if err != nil || lerr != nil {
				t.Fatal(err, lerr)
			}
			if len(got.Documents) != tc.want || len(want.Documents) != tc.want {
				t.Fatalf("remote %d, local %d documents, want %d", len(got.Documents), len(want.Documents), tc.want)
			}
			for i := range got.Documents {
				if got.Documents[i].ID != want.Documents[i].ID || !maps.Equal(got.Documents[i].InternalMeta, want.Documents[i].InternalMeta) {
					t.Fatalf("document %d differs: remote %+v local %+v", i, got.Documents[i], want.Documents[i])
				}
			}
		})
	}
}

func TestRemoteFindByMetaPaginates(t *testing.T) {
	ctx, _, p, base := metaFixture(t)
	rem := remote(t, base, "w r")
	var files []rag.IngestFile
	for _, n := range []string{"a.md", "b.md", "c.md"} {
		files = append(files, rag.IngestFile{Path: n, Content: []byte("# " + n + "\n"), Meta: map[string]string{"k": "v"}})
	}
	if _, err := rem.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: files, Wait: true}); err != nil {
		t.Fatal(err)
	}
	var paths []string
	cursor := ""
	for range 5 {
		pg, err := rem.FindByMeta(ctx, p, rag.MetaQuery{Key: "k", Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range pg.Documents {
			paths = append(paths, d.Path)
		}
		if cursor = pg.NextCursor; cursor == "" {
			break
		}
	}
	if strings.Join(paths, ",") != "a.md,b.md,c.md" {
		t.Fatalf("paged paths = %v", paths)
	}
}

func TestRemoteSetMetaWithoutWriteIsForbidden(t *testing.T) {
	ctx, _, p, base := metaFixture(t)
	if _, err := remote(t, base, "w r").Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Wait: true,
		Files: []rag.IngestFile{{Path: "a.md", Content: []byte("# A\n")}}}); err != nil {
		t.Fatal(err)
	}
	_, err := remote(t, base, "r").SetMeta(ctx, p, rag.MetaChange{Ref: rag.DocRef{Collection: "docs", Path: "a.md"}, Set: map[string]string{"k": "v"}})
	if !errors.Is(err, rag.ErrForbidden) {
		t.Fatalf("SetMeta as reader = %v, want ErrForbidden", err)
	}
}

func TestMetaRoutesRejectBadInput(t *testing.T) {
	_, _, _, base := metaFixture(t)
	hdr := func(m, u, body string) int {
		req, _ := http.NewRequest(m, base+u, strings.NewReader(body))
		req.Header.Set("X-Groups", "w r")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if c := hdr("GET", "/api/v1/meta/bogus/k", ""); c != 400 {
		t.Errorf("bad scope = %d, want 400", c)
	}
	if c := hdr("PATCH", "/api/v1/collections/docs/documents/a.md", `{"set":{"Bad Key":"v"}}`); c != 400 {
		t.Errorf("bad key = %d, want 400", c)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func ptr[T any](v T) *T { return &v }
