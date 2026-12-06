package api_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/client"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// linkFixture serves an engine over HTTP and ingests docs/b.md, docs/c.md and
// docs/dir/a.md, the last with an ingest link a -> c (builds_on).
func linkFixture(t *testing.T) (context.Context, rag.Service, rag.DocRef, rag.DocRef, rag.DocRef) {
	t.Helper()
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	ts := newTestServer(t, e, api.Local(e.LocalPrincipal()))
	svc, err := client.New(ts.URL, "", client.WithPollInterval(5*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	a, b, c := rag.DocRef{Collection: "docs", Path: "dir/a.md"}, rag.DocRef{Collection: "docs", Path: "b.md"}, rag.DocRef{Collection: "docs", Path: "c.md"}
	files := []rag.IngestFile{{Path: b.Path, Content: []byte("# B\n\nbeta\n")}, {Path: c.Path, Content: []byte("# C\n\ngamma\n")},
		{Path: a.Path, Content: []byte("# A\n\nalpha\n"), Links: []rag.Link{{To: c, Relation: rag.RelationBuildsOn}}}}
	for _, fs := range [][]rag.IngestFile{files[:2], files[2:]} {
		if _, err := svc.Ingest(ctx, rag.Principal{}, rag.IngestRequest{Collection: "docs", Files: fs, Wait: true}); err != nil {
			t.Fatal(err)
		}
	}
	return ctx, svc, a, b, c
}

func TestIngestLinkCreatesEdge(t *testing.T) {
	ctx, svc, a, _, c := linkFixture(t)
	ls, err := svc.Links(ctx, rag.Principal{}, a)
	if err != nil || len(ls) != 1 || ls[0].To != c || ls[0].Relation != rag.RelationBuildsOn {
		t.Fatalf("links of a = %+v, %v; want the ingest link a -> c builds_on", ls, err)
	}
}

func TestLinkLinksUnlinkRoundTrip(t *testing.T) {
	ctx, svc, a, b, _ := linkFixture(t)
	if err := svc.Link(ctx, rag.Principal{}, rag.Link{From: a, To: b, Relation: rag.RelationContradicts}); err != nil {
		t.Fatal(err)
	}
	ls, err := svc.Links(ctx, rag.Principal{}, a)
	if err != nil || len(ls) != 2 {
		t.Fatalf("links of a = %+v, %v; want the ingest link and the manual one", ls, err)
	}
	if n, err := svc.Unlink(ctx, rag.Principal{}, a, b, rag.RelationContradicts); err != nil || n != 1 {
		t.Fatalf("unlink = %d, %v; want 1", n, err)
	}
	if ls, err = svc.Links(ctx, rag.Principal{}, a); err != nil || len(ls) != 1 {
		t.Fatalf("links of a after unlink = %+v, %v; want 1", ls, err)
	}
}

func TestGraphCountsLinkedDocuments(t *testing.T) {
	ctx, svc, a, b, _ := linkFixture(t)
	if err := svc.Link(ctx, rag.Principal{}, rag.Link{From: a, To: b, Relation: rag.RelationContradicts}); err != nil {
		t.Fatal(err)
	}
	g, err := svc.Graph(ctx, rag.Principal{}, rag.GraphRequest{Collections: []string{"docs"}, Limit: 10})
	if err != nil || len(g.Nodes) != 3 || len(g.Edges) != 2 {
		t.Fatalf("graph = %+v, %v; want 3 nodes and 2 edges", g, err)
	}
}

func TestLinkToMissingDocumentIsNotFound(t *testing.T) {
	ctx, svc, a, _, _ := linkFixture(t)
	if err := svc.Link(ctx, rag.Principal{}, rag.Link{From: a, To: rag.DocRef{Collection: "docs", Path: "nope.md"}}); !errors.Is(err, rag.ErrNotFound) {
		t.Errorf("link to a missing document: %v, want not found", err)
	}
}

func TestLinkRejectsBadInput(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	ts := newTestServer(t, e, api.Local(e.LocalPrincipal()))
	const mp = "multipart/form-data; boundary=B"
	part := func(name, value string) string {
		return "--B\r\nContent-Disposition: form-data; name=\"" + name + "\"\r\n\r\n" + value + "\r\n"
	}
	file := "--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.md\"\r\n\r\n# A\r\n"
	for name, c := range map[string]struct{ method, path, ctype, body string }{
		"unknown relation":         {"POST", "/api/v1/links", "application/json", `{"from":{"collection":"docs","path":"a.md"},"to":{"collection":"docs","path":"b.md"},"relation":"bogus"}`},
		"unlink without ref":       {"DELETE", "/api/v1/links?from=docs&to=docs/b.md", "application/json", ""},
		"graph bad limit":          {"GET", "/api/v1/graph?limit=0", "application/json", ""},
		"link before a file part":  {"POST", "/api/v1/collections/docs/documents", mp, part("link", "docs/b.md") + "--B--\r\n"},
		"relation before a link":   {"POST", "/api/v1/collections/docs/documents", mp, file + part("relation", "see_also") + "--B--\r\n"},
		"query link without slash": {"POST", "/api/v1/collections/docs/documents?path=a.md&link=nope", "text/markdown", "# A"},
	} {
		t.Run(name, func(t *testing.T) {
			code, body := do(t, c.method, ts.URL+c.path, c.ctype, strings.NewReader(c.body))
			wantStatus(t, code, body, http.StatusBadRequest)
		})
	}
}
