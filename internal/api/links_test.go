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

func TestLinkRoundTripThroughClient(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	ts := newTestServer(t, e, api.Local(e.LocalPrincipal()))
	svc, err := client.New(ts.URL, "", client.WithPollInterval(5*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a, b, c := rag.DocRef{Collection: "docs", Path: "dir/a.md"}, rag.DocRef{Collection: "docs", Path: "b.md"}, rag.DocRef{Collection: "docs", Path: "c.md"}
	files := []rag.IngestFile{{Path: b.Path, Content: []byte("# B\n\nbeta\n")}, {Path: c.Path, Content: []byte("# C\n\ngamma\n")},
		// Ingest links ride on the upload: a -> c is made with the file.
		{Path: a.Path, Content: []byte("# A\n\nalpha\n"), Links: []rag.Link{{To: c, Relation: rag.RelationBuildsOn}}}}
	if _, err := svc.Ingest(ctx, rag.Principal{}, rag.IngestRequest{Collection: "docs", Files: files[:2], Wait: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ingest(ctx, rag.Principal{}, rag.IngestRequest{Collection: "docs", Files: files[2:], Wait: true}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Link(ctx, rag.Principal{}, rag.Link{From: a, To: b, Relation: rag.RelationContradicts}); err != nil {
		t.Fatal(err)
	}
	ls, err := svc.Links(ctx, rag.Principal{}, a)
	if err != nil || len(ls) != 2 {
		t.Fatalf("links of a = %+v, %v; want the ingest link and the manual one", ls, err)
	}
	g, err := svc.Graph(ctx, rag.Principal{}, rag.GraphRequest{Collections: []string{"docs"}, Limit: 10})
	if err != nil || len(g.Nodes) != 3 || len(g.Edges) != 2 {
		t.Fatalf("graph = %+v, %v; want 3 nodes and 2 edges", g, err)
	}
	if n, err := svc.Unlink(ctx, rag.Principal{}, a, b, rag.RelationContradicts); err != nil || n != 1 {
		t.Fatalf("unlink = %d, %v; want 1", n, err)
	}
	if ls, err = svc.Links(ctx, rag.Principal{}, a); err != nil || len(ls) != 1 {
		t.Fatalf("links of a after unlink = %+v, %v; want 1", ls, err)
	}
	if err := svc.Link(ctx, rag.Principal{}, rag.Link{From: a, To: rag.DocRef{Collection: "docs", Path: "nope.md"}}); !errors.Is(err, rag.ErrNotFound) {
		t.Errorf("link to a missing document: %v, want not found", err)
	}
}

func TestLinkRejectsBadInput(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	ts := newTestServer(t, e, api.Local(e.LocalPrincipal()))
	for name, c := range map[string]struct{ method, path, body string }{
		"unknown relation":   {"POST", "/api/v1/links", `{"from":{"collection":"docs","path":"a.md"},"to":{"collection":"docs","path":"b.md"},"relation":"bogus"}`},
		"unlink without ref": {"DELETE", "/api/v1/links?from=docs&to=docs/b.md", ""},
		"graph bad limit":    {"GET", "/api/v1/graph?limit=0", ""},
	} {
		t.Run(name, func(t *testing.T) {
			code, body := do(t, c.method, ts.URL+c.path, "application/json", strings.NewReader(c.body))
			wantStatus(t, code, body, http.StatusBadRequest)
		})
	}
}
