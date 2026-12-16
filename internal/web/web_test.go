package web_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/web"
)

type fakeService struct {
	rag.Service
	ingested []rag.IngestRequest
	jobState rag.JobStatus
}

func (f *fakeService) ListCollections(context.Context, rag.Principal) ([]rag.Collection, error) {
	return []rag.Collection{{Name: "docs", FTSLanguage: "english"}}, nil
}

// Similar pairs the first two documents asked about.
func (f *fakeService) Similar(_ context.Context, _ rag.Principal, req rag.SimilarRequest) ([]rag.SimilarLink, error) {
	if len(req.Docs) < 2 {
		return nil, nil
	}
	return []rag.SimilarLink{{From: req.Docs[0], To: req.Docs[1], Score: 0.81}}, nil
}

func (f *fakeService) Search(_ context.Context, _ rag.Principal, req rag.SearchRequest) ([]rag.SearchHit, error) {
	return []rag.SearchHit{{
		Collection: "docs", Path: "dir/a b.md", Score: 0.5,
		Snippet: "Alpha <script>alert(1)</script> beta",
		Chunk:   rag.Chunk{ID: "c1", HeadingPath: "A > B"},
	}}, nil
}

func (f *fakeService) GetDocument(_ context.Context, _ rag.Principal, ref rag.DocRef, o rag.GetOptions) (rag.Document, error) {
	if ref.Path == "gone.md" {
		return rag.Document{ID: "d3", Collection: ref.Collection, Path: ref.Path, Status: rag.DocReady, Deleted: true, UpdatedAt: time.Now()}, nil
	}
	if ref.Path != "dir/a b.md" {
		return rag.Document{}, rag.ErrNotFound
	}
	d := rag.Document{ID: "d1", Collection: ref.Collection, Path: ref.Path, Status: rag.DocReady, UpdatedAt: time.Now(),
		Meta: map[string]string{"topic": "<b>x</b>"}, InternalMeta: map[string]string{"task-uid": "secret-uid"}}
	if o.Content {
		d.Content = "# A <b>\nthe Needle in a haystack\ntail\n```\n# note\n```\n"
	}
	return d, nil
}

func (f *fakeService) GetChunk(_ context.Context, _ rag.Principal, id rag.ChunkID) (rag.Chunk, error) {
	switch id {
	case "c1":
		return rag.Chunk{ID: id, DocumentID: "d1", HeadingPath: "A > B", Text: "the Needle in a haystack", StartLine: 2, EndLine: 2}, nil
	case "code":
		return rag.Chunk{ID: id, DocumentID: "d1", Kind: rag.KindCode, Lang: "go", Text: "x := \"<b>\" // Needle", StartLine: 2, EndLine: 2}, nil
	case "item":
		return rag.Chunk{ID: id, DocumentID: "d1", Kind: rag.KindListItem, Text: "Needle item\n    more text", StartLine: 2, EndLine: 3}, nil
	case "merged":
		return rag.Chunk{ID: id, DocumentID: "d1", Kind: rag.KindParagraph, Text: "# note", StartLine: 4, EndLine: 6}, nil
	case "other":
		return rag.Chunk{ID: id, DocumentID: "d2", Text: "foreign passage"}, nil
	}
	return rag.Chunk{}, rag.ErrNotFound
}

func (f *fakeService) Links(context.Context, rag.Principal, rag.DocRef) ([]rag.Link, error) {
	return nil, nil
}

func (f *fakeService) Ingest(_ context.Context, _ rag.Principal, req rag.IngestRequest) (rag.IngestResult, error) {
	f.ingested = append(f.ingested, req)
	return rag.IngestResult{JobIDs: []rag.JobID{"j1"}}, nil
}

func (f *fakeService) Job(_ context.Context, _ rag.Principal, id rag.JobID) (rag.Job, error) {
	return rag.Job{ID: id, Kind: rag.JobEmbedDocument, Status: f.jobState, UpdatedAt: time.Now()}, nil
}

func (f *fakeService) ListJobs(context.Context, rag.Principal, rag.JobFilter) ([]rag.Job, error) {
	return []rag.Job{{ID: "j1", Kind: rag.JobEmbedDocument, Status: rag.JobDone, UpdatedAt: time.Now()}}, nil
}

// start mounts the UI the way serve does: through api.Options.UI.
func start(t *testing.T, svc rag.Service, auth api.Authenticator, maxUpload int64) (string, *http.Client) {
	t.Helper()
	ui := web.New(web.Options{Service: svc, Auth: auth, MaxUpload: maxUpload})
	ts := httptest.NewServer(api.New(api.Options{Service: svc, Auth: auth, UI: ui}).Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	return ts.URL, &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func local() api.Authenticator { return api.Local(rag.Principal{Subject: "me"}) }

func get(t *testing.T, c *http.Client, u string, hdr ...string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func csrfOf(t *testing.T, c *http.Client, base string) string {
	t.Helper()
	get(t, c, base+"/collections/docs")
	u, _ := url.Parse(base)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == "anyrag_csrf" {
			return ck.Value
		}
	}
	t.Fatal("no csrf cookie issued")
	return ""
}

func TestUIRequiresTheSameAuthenticatorAsTheAPI(t *testing.T) {
	deny := func(*http.Request) (rag.Principal, error) { return rag.Principal{}, rag.ErrUnauthenticated }
	base, c := start(t, &fakeService{}, deny, 0)
	for _, p := range []string{"/collections", "/collections/docs", "/search?q=x", "/documents/docs/dir/a%20b.md", "/jobs", "/jobs/j1", "/api/v1/collections"} {
		if resp, _ := get(t, c, base+p); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s = %d, want 401", p, resp.StatusCode)
		}
	}
	resp, _ := get(t, c, base+"/static/app.css")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("static asset = %d, want 200", resp.StatusCode)
	}
}

func TestPagesRenderWithStrictCSP(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	for _, p := range []string{"/collections", "/collections/docs", "/search", "/jobs", "/jobs/j1"} {
		resp, body := get(t, c, base+p)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", p, resp.StatusCode, body)
		}
		csp := resp.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "font-src 'self'") || strings.Contains(csp, "unsafe") {
			t.Errorf("%s CSP = %q", p, csp)
		}
		if strings.Contains(body, "<script>") || strings.Contains(body, " onclick=") || strings.Contains(body, "<style") {
			t.Errorf("%s carries inline script or style", p)
		}
	}
	if _, body := get(t, c, base+"/collections"); !strings.Contains(body, `href="/collections/docs"`) {
		t.Errorf("collections page lacks the collection link: %s", body)
	}
}

func TestSearchEscapesAndHighlights(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	resp, body := get(t, c, base+"/search?q=alpha&collection=docs")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("search = %d", resp.StatusCode)
	}
	if strings.Contains(body, "<script>alert") {
		t.Fatalf("snippet markup was not escaped: %s", body)
	}
	for _, want := range []string{"<mark>Alpha</mark>", "&lt;script&gt;", `href="/documents/docs/dir/a%20b.md?chunk=c1&amp;q=alpha#hit"`} {
		if !strings.Contains(body, want) {
			t.Errorf("search page lacks %q", want)
		}
	}
	// htmx asks for the results fragment only.
	_, frag := get(t, c, base+"/search?q=alpha", "HX-Request", "true")
	if strings.Contains(frag, "<html") || !strings.Contains(frag, "<mark>Alpha</mark>") {
		t.Errorf("htmx response is not a bare results fragment: %s", frag)
	}
}

func TestDocumentViewMarksADeletedDocument(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	_, body := get(t, c, base+"/documents/docs/gone.md")
	if !strings.Contains(body, "status deleted") {
		t.Errorf("deleted document not marked: %s", body)
	}
	_, body = get(t, c, base+"/documents/docs/dir/a%20b.md")
	if strings.Contains(body, "deleted") {
		t.Errorf("live document marked deleted: %s", body)
	}
}

func TestDocumentViewShowsPublicMetaNotInternal(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	_, body := get(t, c, base+"/documents/docs/dir/a%20b.md")
	if !strings.Contains(body, "topic") || !strings.Contains(body, "&lt;b&gt;x&lt;/b&gt;") {
		t.Errorf("public meta not shown escaped: %s", body)
	}
	if strings.Contains(body, "task-uid") || strings.Contains(body, "secret-uid") {
		t.Errorf("internal meta leaked into the page: %s", body)
	}
}

func TestDocumentViewHighlightsItsOwnChunkOnly(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	_, body := get(t, c, base+"/documents/docs/dir/a%20b.md?chunk=c1&q=needle")
	if !strings.Contains(body, `<div class="md"><p>the <mark>Needle</mark> in a haystack</p>`) {
		t.Errorf("matched passage not rendered as markdown: %s", body)
	}
	_, body = get(t, c, base+"/documents/docs/dir/a%20b.md?chunk=other&q=foreign")
	if strings.Contains(body, "foreign passage") {
		t.Errorf("a chunk of another document was shown")
	}
	if resp, _ := get(t, c, base+"/documents/docs/missing.md"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing document = %d, want 404", resp.StatusCode)
	}
}

func upload(t *testing.T, c *http.Client, base, token, content string) *http.Response {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("csrf", token)
	fw, _ := mw.CreateFormFile("file", "note.md")
	_, _ = fw.Write([]byte(content))
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, base+"/collections/docs/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp
}

func TestUploadNeedsCSRFTokenAndRedirectsToJob(t *testing.T) {
	svc := &fakeService{}
	base, c := start(t, svc, local(), 1<<20)
	token := csrfOf(t, c, base)
	if resp := upload(t, c, base, "wrong", "# x\n"); resp.StatusCode != http.StatusForbidden || len(svc.ingested) != 0 {
		t.Fatalf("upload with wrong token = %d, ingested %d", resp.StatusCode, len(svc.ingested))
	}
	if resp := upload(t, http.DefaultClient, base, token, "# x\n"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("upload without the cookie = %d, want 403", resp.StatusCode)
	}
	resp := upload(t, c, base, token, "# x\n")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/jobs/j1" {
		t.Fatalf("upload = %d to %q, want 303 to /jobs/j1", resp.StatusCode, resp.Header.Get("Location"))
	}
	if len(svc.ingested) != 1 || svc.ingested[0].Collection != "docs" || svc.ingested[0].Files[0].Path != "note.md" || string(svc.ingested[0].Files[0].Content) != "# x\n" {
		t.Fatalf("ingested %+v", svc.ingested)
	}
}

func TestUploadHonoursTheSizeLimit(t *testing.T) {
	svc := &fakeService{}
	base, c := start(t, svc, local(), 1024)
	token := csrfOf(t, c, base)
	if resp := upload(t, c, base, token, strings.Repeat("a", 4096)); resp.StatusCode != http.StatusRequestEntityTooLarge || len(svc.ingested) != 0 {
		t.Fatalf("oversized upload = %d, ingested %d, want 413 and none", resp.StatusCode, len(svc.ingested))
	}
}

func TestJobPageKeepsPollingOnlyWhileActive(t *testing.T) {
	svc := &fakeService{jobState: rag.JobRunning}
	base, c := start(t, svc, local(), 0)
	_, body := get(t, c, base+"/jobs/j1")
	if !strings.Contains(body, `hx-trigger="every 2s"`) {
		t.Errorf("a running job does not poll: %s", body)
	}
	svc.jobState = rag.JobDone
	_, frag := get(t, c, base+"/jobs/j1", "HX-Request", "true")
	if strings.Contains(frag, "hx-trigger") || !strings.Contains(frag, "done") || strings.Contains(frag, "<html") {
		t.Errorf("finished job fragment keeps polling or is not a fragment: %s", frag)
	}
}

func TestVendoredScriptsMatchRecordedChecksum(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	for name, file := range map[string]string{
		"htmx": "htmx.min.js", "cytoscape": "cytoscape.min.js",
		"layout-base": "layout-base.js", "cose-base": "cose-base.js", "cytoscape-fcose": "cytoscape-fcose.js",
		"fonts/inter": "fonts/inter.woff2", "fonts/jetbrains-mono": "fonts/jetbrains-mono.woff2",
	} {
		ver, err := os.ReadFile("static/" + name + ".VERSION")
		if err != nil {
			t.Fatal(err)
		}
		_, body := get(t, c, base+"/static/"+file)
		sum := sha256.Sum256([]byte(body))
		if !strings.Contains(string(ver), hex.EncodeToString(sum[:])) {
			t.Errorf("served %s checksum %x is not the one in %s.VERSION", name, sum, name)
		}
	}
}

// graphService answers the graph and a search whose second hit is a graph
// neighbour of the first.
type graphService struct{ fakeService }

func (*graphService) Graph(_ context.Context, _ rag.Principal, req rag.GraphRequest) (rag.Graph, error) {
	a, b := rag.DocRef{Collection: "docs", Path: "hub.md"}, rag.DocRef{Collection: "docs", Path: "leaf.md"}
	return rag.Graph{
		Nodes: []rag.GraphNode{{Collection: "docs", Path: "hub.md", Degree: 3}, {Collection: "docs", Path: "leaf.md", Degree: 1}},
		Edges: []rag.Link{{From: a, To: b, Relation: rag.RelationBuildsOn, Origin: "ingest"}},
	}, nil
}

func (*graphService) Search(context.Context, rag.Principal, rag.SearchRequest) ([]rag.SearchHit, error) {
	seed, nb := rag.DocRef{Collection: "docs", Path: "seed.md"}, rag.DocRef{Collection: "docs", Path: "near.md"}
	link := rag.Link{From: seed, To: nb, Relation: rag.RelationSeeAlso}
	return []rag.SearchHit{
		{Collection: "docs", Path: "seed.md", Score: 0.9, Similarity: 0.8, LexicalMatched: true, Snippet: "seed text", Chunk: rag.Chunk{ID: "c1"}, Links: []rag.Link{link}},
		{Collection: "docs", Path: "near.md", Score: 0.4, GraphMatched: true, Snippet: "neighbour text", Chunk: rag.Chunk{ID: "c2"}, Links: []rag.Link{link}},
	}, nil
}

func TestGraphDataMapNamesTopNodeAndRelation(t *testing.T) {
	base, c := start(t, &graphService{}, local(), 0)
	resp, body := get(t, c, base+"/graph/data?similar=0")
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("graph data = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var g struct {
		Nodes []struct{ ID, URL, Label, Collection, Path string }
		Edges []struct {
			Label  string
			Dashed bool
		}
	}
	if err := json.Unmarshal([]byte(body), &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Nodes) != 2 || g.Nodes[0].ID != "docs/hub.md" || g.Nodes[0].URL != "/documents/docs/hub.md" ||
		g.Nodes[0].Label != "hub" || g.Nodes[0].Collection != "docs" || g.Nodes[0].Path != "hub.md" {
		t.Errorf("nodes = %+v", g.Nodes)
	}
	if len(g.Edges) != 1 || g.Edges[0].Label != "builds_on" || !g.Edges[0].Dashed {
		t.Errorf("edges = %+v", g.Edges)
	}
}

func TestGraphDataForAQueryLabelsMethodsAndRelations(t *testing.T) {
	base, c := start(t, &graphService{}, local(), 0)
	_, body := get(t, c, base+"/graph/data?q=alpha")
	for _, want := range []string{`"label":"vector, lexical"`, `"label":"graph"`, `"label":"see_also"`, `"id":"query"`} {
		if !strings.Contains(body, want) {
			t.Errorf("query graph lacks %s: %s", want, body)
		}
	}
}

type bothService struct{ fakeService }

func (*bothService) Search(context.Context, rag.Principal, rag.SearchRequest) ([]rag.SearchHit, error) {
	a, b := rag.DocRef{Collection: "c", Path: "a"}, rag.DocRef{Collection: "c", Path: "b"}
	l := rag.Link{From: a, To: b, Relation: rag.RelationSeeAlso}
	return []rag.SearchHit{
		{Collection: "c", Path: "a", LexicalMatched: true, GraphMatched: true, Snippet: "x", Chunk: rag.Chunk{ID: "c1"}, Links: []rag.Link{l}},
		{Collection: "c", Path: "b", Similarity: 0.5, GraphMatched: true, Snippet: "y", Chunk: rag.Chunk{ID: "c2"}, Links: []rag.Link{l}},
	}, nil
}

func TestViaListsEveryMethodThatSurfacedTheHit(t *testing.T) {
	base, c := start(t, &bothService{}, local(), 0)
	_, body := get(t, c, base+"/search?q=alpha")
	_, data := get(t, c, base+"/graph/data?q=alpha")
	for _, want := range []string{"via vector, graph: see_also from c/a", "via lexical, graph: see_also from c/b"} {
		if !strings.Contains(body, want) {
			t.Errorf("results lack %q: %s", want, body)
		}
	}
	for _, want := range []string{`"label":"vector, graph"`, `"label":"lexical, graph"`} {
		if !strings.Contains(data, want) {
			t.Errorf("graph data lacks %s: %s", want, data)
		}
	}
}

func TestGraphDataHidesDocumentsFromAPrincipalWithoutReadGroup(t *testing.T) {
	byHeader := func(r *http.Request) (rag.Principal, error) {
		p := rag.Principal{Subject: "u"}
		if g := r.Header.Get("X-Test-Group"); g != "" {
			p.Groups = []string{g}
		}
		return p, nil
	}
	base, c := start(t, &aclService{}, byHeader, 0)
	_, body := get(t, c, base+"/graph/data?q=alpha", "X-Test-Group", "strangers")
	var g struct {
		Nodes []struct{ ID string }
		Edges []struct{ ID string }
	}
	if err := json.Unmarshal([]byte(body), &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Nodes) != 1 || g.Nodes[0].ID != "query" || len(g.Edges) != 0 {
		t.Errorf("stranger graph = %s, want only the query node", body)
	}
}

func TestResultsShowViaLineAndGraphLink(t *testing.T) {
	base, c := start(t, &graphService{}, local(), 0)
	_, body := get(t, c, base+"/search?q=alpha")
	for _, want := range []string{"via vector, lexical", "via graph: see_also from docs/seed.md", "show as graph", "q=alpha"} {
		if !strings.Contains(body, want) {
			t.Errorf("results lack %q: %s", want, body)
		}
	}
}

func TestSearchWithNoMethodTickedFallsBackToAllVisibly(t *testing.T) {
	var got []rag.SearchMethod
	svc := &methodSpy{got: &got}
	base, c := start(t, svc, local(), 0)
	_, body := get(t, c, base+"/search?q=alpha")
	if len(got) != 3 || strings.Count(body, " checked>") != 3 {
		t.Errorf("methods = %v, checked boxes = %d; want all three", got, strings.Count(body, " checked>"))
	}
}

type methodSpy struct {
	fakeService
	got *[]rag.SearchMethod
}

func (m *methodSpy) Search(_ context.Context, _ rag.Principal, req rag.SearchRequest) ([]rag.SearchHit, error) {
	*m.got = req.Methods
	return nil, nil
}

// aclService honours the principal: only members of group "readers" may read.
type aclService struct{ fakeService }

func (*aclService) canRead(p rag.Principal) bool { return slices.Contains(p.Groups, "readers") }

func (a *aclService) Search(ctx context.Context, p rag.Principal, req rag.SearchRequest) ([]rag.SearchHit, error) {
	if !a.canRead(p) {
		return nil, nil
	}
	return a.fakeService.Search(ctx, p, req)
}

func (a *aclService) GetDocument(ctx context.Context, p rag.Principal, ref rag.DocRef, opt rag.GetOptions) (rag.Document, error) {
	if !a.canRead(p) {
		return rag.Document{}, rag.ErrNotFound
	}
	return a.fakeService.GetDocument(ctx, p, ref, opt)
}

func TestPrincipalWithoutReadGroupSeesNoContent(t *testing.T) {
	byHeader := func(r *http.Request) (rag.Principal, error) {
		p := rag.Principal{Subject: "u"}
		if r.Header.Get("X-Test-Group") != "" {
			p.Groups = []string{r.Header.Get("X-Test-Group")}
		}
		return p, nil
	}
	base, c := start(t, &aclService{}, byHeader, 0)
	for _, group := range []string{"", "strangers"} {
		resp, body := get(t, c, base+"/documents/docs/dir/a%20b.md?chunk=c1&q=needle", "X-Test-Group", group)
		if resp.StatusCode != http.StatusNotFound || strings.Contains(body, "Needle") || strings.Contains(body, "a b.md") {
			t.Errorf("group %q document = %d, want 404 without content: %s", group, resp.StatusCode, body)
		}
		if _, body := get(t, c, base+"/search?q=alpha", "X-Test-Group", group); strings.Contains(body, "Alpha") || strings.Contains(body, "a b.md") {
			t.Errorf("group %q search leaked a hit: %s", group, body)
		}
	}
	if resp, body := get(t, c, base+"/documents/docs/dir/a%20b.md", "X-Test-Group", "readers"); resp.StatusCode != http.StatusOK || !strings.Contains(body, "a b.md") {
		t.Errorf("reader document = %d: %s", resp.StatusCode, body)
	}
}

func TestUnauthenticatedUploadIsRejected(t *testing.T) {
	svc := &fakeService{}
	deny := func(*http.Request) (rag.Principal, error) { return rag.Principal{}, rag.ErrUnauthenticated }
	base, c := start(t, svc, deny, 0)
	if resp := upload(t, c, base, "any", "# x\n"); resp.StatusCode != http.StatusUnauthorized || len(svc.ingested) != 0 {
		t.Fatalf("unauthenticated upload = %d, ingested %d, want 401 and none", resp.StatusCode, len(svc.ingested))
	}
}

type unrequestedGraphService struct{ fakeService }

func (*unrequestedGraphService) Search(context.Context, rag.Principal, rag.SearchRequest) ([]rag.SearchHit, error) {
	a, b := rag.DocRef{Collection: "c", Path: "a"}, rag.DocRef{Collection: "c", Path: "b"}
	l := rag.Link{From: a, To: b, Relation: rag.RelationSeeAlso}
	return []rag.SearchHit{
		{Collection: "c", Path: "a", Similarity: 0.9, Snippet: "x", Chunk: rag.Chunk{ID: "c1"}, Links: []rag.Link{l}},
		{Collection: "c", Path: "b", Similarity: 0.5, Snippet: "y", Chunk: rag.Chunk{ID: "c2"}, Links: []rag.Link{l}},
	}, nil
}

func TestViaHasNoGraphLabelWhenGraphWasNotRequested(t *testing.T) {
	base, c := start(t, &unrequestedGraphService{}, local(), 0)
	_, body := get(t, c, base+"/search?q=alpha")
	if !strings.Contains(body, "via vector") {
		t.Errorf("hits are not labelled vector: %s", body)
	}
	if strings.Contains(body, "see_also from") {
		t.Errorf("linked vector hits labelled graph: %s", body)
	}
}

func TestUIUnauthenticatedChallengeNamesMetadataAndScope(t *testing.T) {
	deny := func(*http.Request) (rag.Principal, error) { return rag.Principal{}, rag.ErrUnauthenticated }
	res := api.NewProtectedResource("https://rag.example.com", "https://idp.example.com")
	ui := web.New(web.Options{Service: &fakeService{}, Auth: deny, Resource: res})
	ts := httptest.NewServer(api.New(api.Options{Service: &fakeService{}, Auth: deny, UI: ui}).Handler())
	defer ts.Close()
	resp, _ := get(t, http.DefaultClient, ts.URL+"/collections")
	want := `Bearer resource_metadata="https://rag.example.com/.well-known/oauth-protected-resource", scope="openid profile email offline_access"`
	if got := resp.Header.Get("WWW-Authenticate"); resp.StatusCode != http.StatusUnauthorized || got != want {
		t.Errorf("UI 401 = %d %q, want %q", resp.StatusCode, got, want)
	}
}

func TestDocumentSourceViewShowsNumberedSourceWithTheChunkLinesMarked(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	_, body := get(t, c, base+"/documents/docs/dir/a%20b.md?chunk=c1&q=needle&view=source")
	for _, want := range []string{`<span data-n="1"># A &lt;b&gt;</span>`, `<span data-n="2" id="hit" class="hl">the Needle in a haystack</span>`, `<span data-n="3">tail</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("source lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, `data-n="7"`) {
		t.Errorf("trailing newline added an empty line: %s", body)
	}
}

func TestSidebarMarksTheCurrentSection(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	for path, want := range map[string]string{
		"/search":                      `href="/search" class="on"`,
		"/collections/docs":            `href="/collections" class="on"`,
		"/documents/docs/dir/a%20b.md": `href="/collections" class="on"`,
		"/jobs":                        `href="/jobs" class="on"`,
	} {
		_, body := get(t, c, base+path)
		if !strings.Contains(body, want) || strings.Count(body, `class="on"`) != 1 {
			t.Errorf("%s: want exactly one current entry %q", path, want)
		}
	}
}

func TestGraphDataAddsSimilarEdgesUnlessTurnedOff(t *testing.T) {
	base, c := start(t, &graphService{}, local(), 0)
	_, body := get(t, c, base+"/graph/data")
	for _, want := range []string{`"similar":true`, `"label":"similar 0.81"`, `"source":"docs/hub.md","target":"docs/leaf.md"`} {
		if !strings.Contains(body, want) {
			t.Errorf("graph data lacks %s: %s", want, body)
		}
	}
	if _, off := get(t, c, base+"/graph/data?similar=0"); strings.Contains(off, `"similar":true`) {
		t.Errorf("similar=0 still has similar edges: %s", off)
	}
}

func TestGraphPreviewReturnsDocumentTextAsJSON(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	resp, body := get(t, c, base+"/graph/preview?collection=docs&path="+url.QueryEscape("dir/a b.md"))
	var pv struct {
		Content string
		Meta    map[string]string
	}
	if err := json.Unmarshal([]byte(body), &pv); resp.StatusCode != http.StatusOK || err != nil || pv.Content == "" || pv.Meta["topic"] != "<b>x</b>" {
		t.Fatalf("preview = %d %s (%v)", resp.StatusCode, body, err)
	}
	if resp, _ := get(t, c, base+"/graph/preview?collection=docs&path=nope.md"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing document preview = %d, want 404", resp.StatusCode)
	}
	if resp, _ := get(t, c, base+"/graph/preview?collection=docs"); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("preview without path = %d, want 400", resp.StatusCode)
	}
}

func TestDocumentPageDefaultsToTheRenderedViewWithTheHitHighlighted(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	_, body := get(t, c, base+"/documents/docs/dir/a%20b.md?chunk=c1&q=needle")
	for _, want := range []string{
		`<div class="blk hl" data-l1="2" data-l2="3" id="hit"><p>the Needle in a haystack`,
		`<div class="blk" data-l1="1" data-l2="1"><h1`,
		`href="/documents/docs/dir/a%20b.md?chunk=c1&amp;q=needle&amp;view=source#hit"`,
		`href="/documents/docs/dir/a%20b.md?chunk=c1&amp;q=needle&amp;view=rendered#hit"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("rendered view lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, `data-n="1"`) || strings.Contains(body, "style=") {
		t.Errorf("source lines or inline style in the default view: %s", body)
	}
}

func TestDocumentPageSwitchesToSourceAndBack(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	_, body := get(t, c, base+"/documents/docs/dir/a%20b.md?view=source")
	if !strings.Contains(body, `<span data-n="2">the Needle in a haystack</span>`) || strings.Contains(body, `class="blk`) {
		t.Errorf("?view=source did not show the source lines: %s", body)
	}
	_, body = get(t, c, base+"/documents/docs/dir/a%20b.md?view=rendered")
	if !strings.Contains(body, `class="blk`) || strings.Contains(body, `data-n="2"`) {
		t.Errorf("?view=rendered did not show the rendered view: %s", body)
	}
}

func TestDocumentPassageRendersCodeAndListItemChunksByKind(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	_, body := get(t, c, base+"/documents/docs/dir/a%20b.md?chunk=code&q=needle")
	for _, want := range []string{`<pre><code class="language-go">x := &#34;&lt;b&gt;&#34; // <mark>Needle</mark></code></pre>`} {
		if !strings.Contains(body, want) {
			t.Errorf("code passage lacks %q: %s", want, body)
		}
	}
	_, body = get(t, c, base+"/documents/docs/dir/a%20b.md?chunk=item&q=needle")
	if !strings.Contains(body, `<li><mark>Needle</mark> item`) || !strings.Contains(body, "more text") {
		t.Errorf("list item passage not a list: %s", body)
	}
}

func TestDocumentViewSwitchKeepsQueryAndSkipsHitWithoutChunk(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	for _, u := range []string{"/documents/docs/dir/a%20b.md?q=needle", "/documents/docs/dir/a%20b.md?q=needle&view=bogus"} {
		_, body := get(t, c, base+u)
		for _, want := range []string{
			`href="/documents/docs/dir/a%20b.md?q=needle&amp;view=source"`,
			`href="/documents/docs/dir/a%20b.md?q=needle&amp;view=rendered" class="cur" aria-current="true"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q: %s", u, want, body)
			}
		}
		if strings.Contains(body, "view=source#hit") || strings.Contains(body, `data-n="1"`) {
			t.Errorf("%s: hit anchor without a chunk, or not the rendered view: %s", u, body)
		}
	}
}

// A merged chunk stores code without its fences; the passage is rebuilt from
// the document content, so a "#" line stays code and not a heading.
func TestDocumentPassageIsRebuiltFromTheDocumentContent(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	_, body := get(t, c, base+"/documents/docs/dir/a%20b.md?chunk=merged")
	if !strings.Contains(body, "<pre><code># note\n</code></pre>") || strings.Contains(body, "<h1>note") {
		t.Errorf("merged passage not rendered from the source lines: %s", body)
	}
}
