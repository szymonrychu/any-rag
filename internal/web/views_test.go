package web_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/auth"
	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/web"
)

type viewsService struct{ rag.Service }

var (
	docA = rag.DocRef{Collection: "docs", Path: "a.md"}
	docB = rag.DocRef{Collection: "docs", Path: "dir/b.md"}
	docC = rag.DocRef{Collection: "notes", Path: "c.md"}

	linkAB = rag.Link{From: docA, To: docB, Relation: rag.RelationRelatesTo}
	linkAC = rag.Link{From: docA, To: docC, Relation: rag.RelationBuildsOn, Origin: "ingest"}
	linkCA = rag.Link{From: docC, To: docA, Relation: rag.RelationSeeAlso}
)

func (viewsService) ListCollections(context.Context, rag.Principal) ([]rag.Collection, error) {
	return []rag.Collection{{Name: "docs"}, {Name: "notes"}}, nil
}

func (viewsService) Graph(context.Context, rag.Principal, rag.GraphRequest) (rag.Graph, error) {
	return rag.Graph{
		Nodes: []rag.GraphNode{{Collection: "docs", Path: "a.md", Degree: 2}, {Collection: "docs", Path: "dir/b.md", Degree: 1}, {Collection: "notes", Path: "c.md", Degree: 1}},
		Edges: []rag.Link{linkAB, linkAC},
	}, nil
}

func (viewsService) Similar(_ context.Context, _ rag.Principal, req rag.SimilarRequest) ([]rag.SimilarLink, error) {
	return []rag.SimilarLink{{From: req.Docs[0], To: req.Docs[len(req.Docs)-1], Score: 0.8}}, nil
}

func (viewsService) Search(context.Context, rag.Principal, rag.SearchRequest) ([]rag.SearchHit, error) {
	return []rag.SearchHit{
		{Collection: "docs", Path: "a.md", Similarity: 0.9, Snippet: "alpha beta", Chunk: rag.Chunk{ID: "c1", HeadingPath: "A"}, Links: []rag.Link{linkAB}},
		{Collection: "docs", Path: "dir/b.md", LexicalMatched: true, Snippet: "beta", Chunk: rag.Chunk{ID: "c2"}, Links: []rag.Link{linkAB}},
	}, nil
}

func (viewsService) GetDocument(_ context.Context, _ rag.Principal, ref rag.DocRef, _ rag.GetOptions) (rag.Document, error) {
	return rag.Document{ID: "d1", Collection: ref.Collection, Path: ref.Path, Status: rag.DocReady, SizeBytes: 23, Version: 2, WriteGroups: []string{"eng"},
		FrontMatter: map[string]any{"title": "A"}, Meta: map[string]string{"topic": "x"}, Content: "# A\none\ntwo\nthree\n"}, nil
}

func (viewsService) GetChunk(context.Context, rag.Principal, rag.ChunkID) (rag.Chunk, error) {
	return rag.Chunk{ID: "c1", DocumentID: "d1", HeadingPath: "A", Text: "one two", StartLine: 2, EndLine: 3, StartByte: 4, EndByte: 11}, nil
}

func (viewsService) Links(context.Context, rag.Principal, rag.DocRef) ([]rag.Link, error) {
	return []rag.Link{linkAB, linkCA}, nil
}

func startViews(t *testing.T, authn api.Authenticator) string {
	t.Helper()
	ts := httptest.NewServer(web.NewViews(web.Options{Service: viewsService{}, Auth: authn, Log: slog.New(slog.DiscardHandler)}))
	t.Cleanup(ts.Close)
	return ts.URL
}

func viewGet(t *testing.T, url string, v any, header ...string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if v != nil {
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("%s: %v: %s", url, err, b)
		}
	}
	return resp.StatusCode
}

func TestViewsRequireToken(t *testing.T) {
	iss := authtest.New(t)
	tenancy := config.Tenancy{DefaultTenant: "default", Tenants: []config.TenantConfig{
		{Name: "acme", Groups: []string{"acme"}}, {Name: "beta", Groups: []string{"beta"}},
	}}
	v, err := auth.New(t.Context(), config.Auth{OIDC: config.OIDC{Issuer: iss.URL, Audience: authtest.Audience}, Claims: config.Claims{Groups: "groups"}},
		tenancy, func(p rag.Principal) rag.Principal { return p })
	if err != nil {
		t.Fatal(err)
	}
	base := startViews(t, v.Authenticate)

	var body map[string]string
	if code := viewGet(t, base+"/views/graph", &body); code != http.StatusUnauthorized || body["error"] != "unauthenticated" {
		t.Fatalf("no token = %d %v, want 401 unauthenticated", code, body)
	}
	token := iss.Token(t, map[string]any{"groups": []string{"acme", "beta"}})
	if code := viewGet(t, base+"/views/graph", &body, "Authorization", "Bearer "+token); code != http.StatusForbidden || body["error"] != "forbidden" {
		t.Fatalf("two tenants, no header = %d %v, want 403 forbidden", code, body)
	}
}

type graphBody struct {
	Nodes []struct {
		ID, Kind, Collection string
		Degree               int
		Slot                 string
	}
	Edges []struct {
		ID, Source, Target, Relation string
		Dashed, Similar              bool
		Score                        float64
	}
}

func TestGraphView(t *testing.T) {
	base := startViews(t, api.Local(rag.Principal{Subject: "me"}))

	var g graphBody
	if code := viewGet(t, base+"/views/graph?limit=50", &g); code != http.StatusOK {
		t.Fatalf("graph = %d", code)
	}
	slots := map[string]string{}
	for _, n := range g.Nodes {
		slots[n.Collection] = n.Slot
	}
	if len(g.Nodes) != 3 || slots["docs"] == slots["notes"] || g.Nodes[0].Degree != 2 {
		t.Fatalf("nodes = %+v, want 3 with a slot per collection and degrees", g.Nodes)
	}
	var st struct {
		Slots map[string]struct{ Fill, Border string }
	}
	viewGet(t, base+"/views/graph-style", &st)
	for _, n := range g.Nodes {
		if st.Slots[n.Slot].Fill == "" {
			t.Errorf("node slot %q is not a graph-style slot", n.Slot)
		}
	}
	var links, similar int
	for _, e := range g.Edges {
		if e.Similar {
			similar++
			if e.Score != 0.8 {
				t.Errorf("similar score = %v, want 0.8", e.Score)
			}
		} else {
			links++
		}
	}
	if links != 2 || similar != 1 {
		t.Fatalf("edges = %+v, want 2 links and 1 similar", g.Edges)
	}

	var s graphBody
	viewGet(t, base+"/views/graph?q=beta&similar=0", &s)
	if len(s.Nodes) != 3 || s.Nodes[0].Kind != "query" || len(s.Edges) != 3 {
		t.Fatalf("search graph = %+v, want query node, 2 hits, 2 query edges and the link among hits", s)
	}
}

func TestDocumentView(t *testing.T) {
	base := startViews(t, api.Local(rag.Principal{Subject: "me"}))
	var d struct {
		Version     int
		WriteGroups []string `json:"write_groups"`
		Lines       []struct {
			N   int
			Hit bool
		}
		Range       struct{ Start, End int }
		FrontMatter map[string]any `json:"front_matter"`
		Meta        map[string]string
		Out, In     []struct{ Relation, Path string }
	}
	if code := viewGet(t, base+"/views/document/docs/a.md?chunk=c1", &d); code != http.StatusOK {
		t.Fatalf("document = %d", code)
	}
	var marked []int
	for _, l := range d.Lines {
		if l.Hit {
			marked = append(marked, l.N)
		}
	}
	if len(d.Lines) != 4 || len(marked) != 2 || marked[0] != 2 || marked[1] != 3 || d.Range.Start != 2 || d.Range.End != 3 {
		t.Fatalf("lines = %+v range %+v, want 4 lines with 2 and 3 marked", d.Lines, d.Range)
	}
	if d.Version != 2 || len(d.WriteGroups) != 1 || d.WriteGroups[0] != "eng" || d.FrontMatter["title"] != "A" || d.Meta["topic"] != "x" {
		t.Fatalf("details = %+v", d)
	}
	if len(d.Out) != 1 || d.Out[0].Path != "dir/b.md" || len(d.In) != 1 || d.In[0].Path != "c.md" {
		t.Fatalf("related out %+v in %+v, want b out and c in", d.Out, d.In)
	}
}
