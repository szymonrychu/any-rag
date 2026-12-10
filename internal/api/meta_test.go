package api_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/client"
	"github.com/szymonrychu/any-rag/internal/config"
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
	for _, tc := range []struct{ name, method, url, body string }{
		{"bad scope", "GET", "/api/v1/meta/bogus/k", ""},
		{"bad key", "PATCH", "/api/v1/collections/docs/documents/a.md", `{"set":{"Bad Key":"v"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(tc.method, base+tc.url, strings.NewReader(tc.body))
			req.Header.Set("X-Groups", "w r")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != 400 {
				t.Errorf("status = %d, want 400", resp.StatusCode)
			}
		})
	}
}

func TestRemoteFindByMetaOddValuesRoundTrip(t *testing.T) {
	ctx, local, p, base := metaFixture(t)
	rem := remote(t, base, "w r")
	values := []string{"a/../b", "x/", "a//b", "/lead", ".", "..", "a.b", "50% off", "q?x#y"}
	var files []rag.IngestFile
	for i, v := range values {
		files = append(files, rag.IngestFile{Path: fmt.Sprintf("d%d.md", i), Content: []byte("# D\n"), Meta: map[string]string{"k": v}})
	}
	if _, err := rem.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: files, Wait: true}); err != nil {
		t.Fatal(err)
	}
	for i, v := range values {
		t.Run(v, func(t *testing.T) {
			q := rag.MetaQuery{Key: "k", Value: ptr(v)}
			got, err := rem.FindByMeta(ctx, p, q)
			want, lerr := local.FindByMeta(ctx, p, q)
			if err != nil || lerr != nil {
				t.Fatal(err, lerr)
			}
			if len(got.Documents) != 1 || got.Documents[0].Path != fmt.Sprintf("d%d.md", i) || len(want.Documents) != 1 || want.Documents[0].Path != got.Documents[0].Path {
				t.Fatalf("remote %+v, local %+v", got.Documents, want.Documents)
			}
		})
	}
}

func TestFindByMetaEmptyValueIsInvalid(t *testing.T) {
	ctx, local, p, base := metaFixture(t)
	rem := remote(t, base, "w r")
	for name, svc := range map[string]rag.Service{"local": local, "remote": rem} {
		t.Run(name, func(t *testing.T) {
			if _, err := svc.FindByMeta(ctx, p, rag.MetaQuery{Key: "k", Value: ptr("")}); !errors.Is(err, rag.ErrInvalid) {
				t.Fatalf("FindByMeta empty value = %v, want ErrInvalid", err)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func ptr[T any](v T) *T { return &v }

var fieldsCfg = []config.MetaField{
	{Name: "task-uid", Description: "uid of the task", Pattern: `T-\d+`, Required: true},
	{Name: "note", Collections: []string{"other"}},
}

func fieldsRemote(t *testing.T) (context.Context, rag.Service, rag.Principal) {
	t.Helper()
	gate := make(chan struct{})
	close(gate)
	e := newEngineWith(t, gate, func(c *config.Config) { c.Meta.Fields = fieldsCfg })
	tenant := e.LocalPrincipal().TenantID
	ts := newTestServer(t, e, func(r *http.Request) (rag.Principal, error) {
		return e.Resolve(rag.Principal{Subject: "u", TenantID: tenant, Groups: []string{"w", "r"}}), nil
	})
	return context.Background(), remote(t, ts.URL, "w r"), e.LocalPrincipal()
}

func TestRemoteMetaFieldsEqualServerConfig(t *testing.T) {
	ctx, rem, p := fieldsRemote(t)
	got, err := rem.MetaFields(ctx, p)
	want := []rag.MetaField{{Name: "task-uid", Description: "uid of the task", Pattern: `T-\d+`, Required: true}, {Name: "note", Collections: []string{"other"}}}
	if err != nil || !slices.EqualFunc(got, want, func(a, b rag.MetaField) bool {
		return a.Name == b.Name && a.Description == b.Description && a.Pattern == b.Pattern && a.Required == b.Required && slices.Equal(a.Collections, b.Collections)
	}) {
		t.Fatalf("MetaFields = %+v, %v; want %+v", got, err, want)
	}
}

func TestRemoteIngestWithoutWarnMissingRejectsNewDocumentWithoutRequiredField(t *testing.T) {
	ctx, rem, p := fieldsRemote(t)
	_, err := rem.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{{Path: "n.md", Content: []byte("# N\n")}}})
	if !errors.Is(err, rag.ErrInvalid) || !strings.Contains(err.Error(), "task-uid") {
		t.Fatalf("err = %v, want ErrInvalid naming task-uid", err)
	}
	if _, err := rem.GetDocument(ctx, p, rag.DocRef{Collection: "docs", Path: "n.md"}, rag.GetOptions{}); !errors.Is(err, rag.ErrNotFound) {
		t.Fatalf("rejected document was written: %v", err)
	}
}

func TestRemoteIngestWithWarnMissingWritesDocumentAndReturnsWarning(t *testing.T) {
	ctx, rem, p := fieldsRemote(t)
	res, err := rem.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", WarnMissing: true, Files: []rag.IngestFile{{Path: "n.md", Content: []byte("# N\n")}}})
	if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "task-uid") {
		t.Fatalf("ingest = %+v, %v; want one warning naming task-uid", res, err)
	}
	if _, err := rem.GetDocument(ctx, p, rag.DocRef{Collection: "docs", Path: "n.md"}, rag.GetOptions{}); err != nil {
		t.Fatalf("document not written: %v", err)
	}
}
