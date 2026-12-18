package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// slowEmbedder blocks document embedding until gate is closed.
type slowEmbedder struct{ gate chan struct{} }

func (slowEmbedder) Space() embed.Space { return embed.Space{Provider: "stub", Model: "m", Dims: 4} }
func (slowEmbedder) MaxTokens() int     { return 64 }
func (slowEmbedder) EmbedQuery(context.Context, string) ([]float32, error) {
	return []float32{1, 0, 0, 0}, nil
}

func (s slowEmbedder) EmbedDocuments(ctx context.Context, ts []string) ([][]float32, error) {
	select {
	case <-s.gate:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	out := make([][]float32, len(ts))
	for i := range out {
		out[i] = []float32{1, 0, 0, 0}
	}
	return out, nil
}

// newEngine opens an engine on a temp SQLite database with the slow stub and
// a running worker.
func newEngine(t *testing.T, gate chan struct{}) *engine.Engine {
	t.Helper()
	return newEngineWith(t, gate, nil)
}

// newEngineWith is newEngine after tune changed the config.
func newEngineWith(t *testing.T, gate chan struct{}, tune func(*config.Config)) *engine.Engine {
	t.Helper()
	cfg := config.Default()
	cfg.Database = config.Database{Driver: "sqlite", URL: "file:" + filepath.Join(t.TempDir(), "a.db")}
	cfg.Embedders = map[string]config.Embedder{"e": {Kind: config.EmbedderKindLocal, Model: "m"}}
	cfg.Collections = []config.Collection{{Name: "docs", Embedder: "e"}}
	cfg.Access.Rules = []config.AccessRule{{Collection: "*", Path: "**", Read: []string{"r"}, Write: []string{"w"}}}
	if tune != nil {
		tune(&cfg)
	}
	e, err := engine.New(context.Background(), &cfg, engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) {
		return slowEmbedder{gate}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = e.Run(ctx, 1); close(done) }()
	t.Cleanup(func() { cancel(); <-done; _ = e.Close() })
	return e
}

func newTestServer(t *testing.T, svc rag.Service, auth api.Authenticator) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(api.New(api.Options{Service: svc, Auth: auth}).Handler())
	t.Cleanup(ts.Close)
	return ts
}

func do(t *testing.T, method, url, ctype string, body io.Reader) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func wantStatus(t *testing.T, got int, body []byte, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("status = %d, want %d; body %s", got, want, body)
	}
}

func TestQueuedIngestReturnsBeforeEmbeddingThenSearchWorks(t *testing.T) {
	gate := make(chan struct{})
	e := newEngine(t, gate)
	ts := newTestServer(t, e, api.Local(e.LocalPrincipal()))

	code, body := do(t, "POST", ts.URL+"/api/v1/collections/docs/documents?path=birds.md", "text/markdown", strings.NewReader("# Birds\n\nBirds sing at dawn.\n"))
	wantStatus(t, code, body, http.StatusAccepted)
	var res rag.IngestResult
	if err := json.Unmarshal(body, &res); err != nil || len(res.JobIDs) != 1 {
		t.Fatalf("body %s: %v", body, err)
	}

	// The embedder is still blocked: the document is pending, the job not done.
	code, body = do(t, "GET", ts.URL+"/api/v1/collections/docs/documents/birds.md", "", nil)
	wantStatus(t, code, body, http.StatusOK)
	var doc rag.Document
	if err := json.Unmarshal(body, &doc); err != nil || doc.Status != rag.DocPending {
		t.Fatalf("document %s (%v), want pending", body, err)
	}

	close(gate)
	deadline := time.Now().Add(30 * time.Second)
	for {
		code, body = do(t, "GET", ts.URL+"/api/v1/jobs/"+string(res.JobIDs[0]), "", nil)
		wantStatus(t, code, body, http.StatusOK)
		var j rag.Job
		_ = json.Unmarshal(body, &j)
		if j.Status == rag.JobDone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s never finished: %s", res.JobIDs[0], body)
		}
		time.Sleep(20 * time.Millisecond)
	}
	code, body = do(t, "POST", ts.URL+"/api/v1/search", "application/json", strings.NewReader(`{"query":"birds sing","methods":["vector"]}`))
	wantStatus(t, code, body, http.StatusOK)
	var hits []rag.SearchHit
	if err := json.Unmarshal(body, &hits); err != nil || len(hits) == 0 || hits[0].Path != "birds.md" {
		t.Fatalf("search %s (%v), want birds.md first", body, err)
	}
}

func TestAPIEndToEnd(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	ts := newTestServer(t, e, api.Local(e.LocalPrincipal()))
	u := ts.URL + "/api/v1"

	code, body := do(t, "POST", u+"/collections", "application/json", strings.NewReader(`{"name":"notes","embedder":"e"}`))
	wantStatus(t, code, body, http.StatusCreated)
	code, body = do(t, "GET", u+"/collections", "", nil)
	wantStatus(t, code, body, http.StatusOK)
	var cols []rag.Collection
	if err := json.Unmarshal(body, &cols); err != nil || len(cols) != 2 {
		t.Fatalf("collections %s (%v), want docs and notes", body, err)
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range []string{"a/one.md", "two.md"} {
		w, _ := mw.CreateFormFile("file", f)
		_, _ = w.Write([]byte("# " + f + "\n\nbody of " + f + "\n"))
	}
	_ = mw.Close()
	code, body = do(t, "POST", u+"/collections/notes/documents", mw.FormDataContentType(), &buf)
	wantStatus(t, code, body, http.StatusAccepted)

	code, body = do(t, "GET", u+"/collections/notes/documents/a/one.md", "", nil)
	wantStatus(t, code, body, http.StatusOK)
	var doc rag.Document
	if err := json.Unmarshal(body, &doc); err != nil || doc.Path != "a/one.md" {
		t.Fatalf("nested path document %s (%v)", body, err)
	}
	code, body = do(t, "GET", u+"/whoami", "", nil)
	wantStatus(t, code, body, http.StatusOK)
	code, body = do(t, "DELETE", u+"/collections/notes/documents/a/one.md", "", nil)
	wantStatus(t, code, body, http.StatusNoContent)
	code, body = do(t, "DELETE", u+"/collections/notes", "", nil)
	wantStatus(t, code, body, http.StatusNoContent)
}

func TestErrorsMapToStatuses(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	u := newTestServer(t, e, api.Local(e.LocalPrincipal())).URL + "/api/v1"
	denied := newTestServer(t, e, func(*http.Request) (rag.Principal, error) { return rag.Principal{}, rag.ErrUnauthenticated }).URL + "/api/v1"
	reader := newTestServer(t, e, api.Local(rag.Principal{Subject: "r", TenantID: "default", Groups: []string{"x"}})).URL + "/api/v1"

	for _, tc := range []struct {
		name, method, url, ctype, body string
		want                           int
	}{
		{"unauthenticated", "GET", denied + "/whoami", "", "", 401},
		{"unknown document", "GET", u + "/collections/docs/documents/nope.md", "", "", 404},
		{"unknown job", "GET", u + "/jobs/nope", "", "", 404},
		{"non-admin create collection", "POST", reader + "/collections", "application/json", `{"name":"x","embedder":"e"}`, 403},
		{"malformed json", "POST", u + "/search", "application/json", `{`, 400},
		{"unknown json field", "POST", u + "/search", "application/json", `{"query":"a","bogus":1}`, 400},
		{"empty query", "POST", u + "/search", "application/json", `{"query":""}`, 400},
		{"whitespace query", "POST", u + "/search", "application/json", `{"query":"  "}`, 400},
		{"upload without path", "POST", u + "/collections/docs/documents", "text/markdown", "# x", 400},
		{"sync changes of an unknown collection", "GET", u + "/sync/changes?collection=nope", "", "", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := do(t, tc.method, tc.url, tc.ctype, strings.NewReader(tc.body))
			wantStatus(t, code, body, tc.want)
		})
	}
}

func TestErrorBodiesDoNotLeakStoreDetail(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	u := newTestServer(t, e, api.Local(e.LocalPrincipal())).URL + "/api/v1"
	code, body := do(t, "GET", u+"/collections/docs/documents/secret-name.md", "", nil)
	wantStatus(t, code, body, http.StatusNotFound)
	if strings.Contains(string(body), "secret-name") || strings.Contains(string(body), "docs") {
		t.Fatalf("404 body leaks request or store detail: %s", body)
	}
	code, body = do(t, "GET", u+"/jobs/job-id-123", "", nil)
	wantStatus(t, code, body, http.StatusNotFound)
	if strings.Contains(string(body), "job-id-123") {
		t.Fatalf("404 body leaks the job id: %s", body)
	}
}

func TestReadyzFailsWhenStoreIsClosed(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	ts := newTestServer(t, e, api.Local(e.LocalPrincipal()))
	code, body := do(t, "GET", ts.URL+"/readyz", "", nil)
	wantStatus(t, code, body, http.StatusOK)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	code, body = do(t, "GET", ts.URL+"/readyz", "", nil)
	wantStatus(t, code, body, http.StatusServiceUnavailable)
}

func TestUploadOverLimitIs413(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	ts := httptest.NewServer(api.New(api.Options{Service: e, Auth: api.Local(e.LocalPrincipal()), MaxUpload: 16}).Handler())
	t.Cleanup(ts.Close)
	code, body := do(t, "POST", ts.URL+"/api/v1/collections/docs/documents?path=big.md", "text/markdown", strings.NewReader(strings.Repeat("x", 100)))
	wantStatus(t, code, body, http.StatusRequestEntityTooLarge)
}

func TestCheckBind(t *testing.T) {
	for _, tc := range []struct {
		listen   string
		auth     bool
		insecure bool
		ok       bool
	}{
		{"127.0.0.1:7878", false, false, true},
		{"[::1]:7878", false, false, true},
		{"[::]:7878", false, false, false},
		{"localhost:7878", false, false, true},
		{"0.0.0.0:7878", false, false, false},
		{":7878", false, false, false},
		{"192.0.2.10:7878", false, false, false},
		{"example.com:7878", false, false, false},
		{"0.0.0.0:7878", true, false, true},
		{"0.0.0.0:7878", false, true, true},
	} {
		if err := api.CheckBind(tc.listen, tc.auth, tc.insecure); (err == nil) != tc.ok {
			t.Errorf("CheckBind(%q, auth=%v, insecure=%v) = %v, want ok=%v", tc.listen, tc.auth, tc.insecure, err, tc.ok)
		}
	}
}

// TestUnauthenticatedIsLoggedAtDebugWithItsReasonOnly: a 401 is routine (every
// expired token), so it logs at Debug and only the fixed reason category,
// never the error text that may carry token or claim values.
func TestUnauthenticatedIsLoggedAtDebugWithItsReasonOnly(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	deny := func(*http.Request) (rag.Principal, error) {
		return rag.Principal{}, fmt.Errorf("%w: aud was other-audience", rag.Unauthenticated{Reason: "bad audience"})
	}
	for _, tc := range []struct {
		level slog.Level
		want  string
	}{{slog.LevelInfo, ""}, {slog.LevelDebug, "reason=\"bad audience\""}} {
		var logs bytes.Buffer
		ts := httptest.NewServer(api.New(api.Options{Service: e, Auth: deny,
			Log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: tc.level}))}).Handler())
		code, body := do(t, "GET", ts.URL+"/api/v1/whoami", "", nil)
		ts.Close()
		wantStatus(t, code, body, http.StatusUnauthorized)
		got := logs.String()
		if !strings.Contains(got, tc.want) || (tc.want == "" && got != "") || strings.Contains(got, "other-audience") {
			t.Errorf("level %v: logs %q, want %q and no claim values", tc.level, got, tc.want)
		}
	}
}

// TestMCPHasItsOwnPathSuffixedResourceMetadata: MCP clients (Claude custom
// connectors) require the metadata resource to equal the /mcp URL, so /mcp
// gets RFC 9728 path-suffixed metadata and its 401 names that document.
func TestMCPHasItsOwnPathSuffixedResourceMetadata(t *testing.T) {
	deny := func(*http.Request) (rag.Principal, error) { return rag.Principal{}, rag.ErrUnauthenticated }
	ts := httptest.NewServer(api.New(api.Options{Auth: deny, MCP: http.NotFoundHandler(),
		Resource: api.NewProtectedResource("https://rag.example.com/", "https://idp.example.com")}).Handler())
	defer ts.Close()
	code, body := do(t, "GET", ts.URL+"/.well-known/oauth-protected-resource/mcp", "", nil)
	wantStatus(t, code, body, http.StatusOK)
	want := `{"resource":"https://rag.example.com/mcp","authorization_servers":["https://idp.example.com"],"bearer_methods_supported":["header"],"scopes_supported":["openid","profile","email","offline_access"]}`
	if strings.TrimSpace(string(body)) != want {
		t.Errorf("mcp metadata = %s, want %s", body, want)
	}
	resp, err := http.Post(ts.URL+"/mcp", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := resp.Header.Get("WWW-Authenticate"); resp.StatusCode != http.StatusUnauthorized || got != `Bearer resource_metadata="https://rag.example.com/.well-known/oauth-protected-resource/mcp", scope="openid profile email offline_access"` {
		t.Errorf("/mcp without a token = %d %q, want 401 naming the /mcp metadata", resp.StatusCode, got)
	}
}

// A refused bearer token gets error="invalid_token" so that the client
// refreshes it; a request with no token gets none.
func TestRefusedBearerTokenGetsInvalidTokenChallenge(t *testing.T) {
	deny := func(*http.Request) (rag.Principal, error) { return rag.Principal{}, rag.ErrUnauthenticated }
	ts := httptest.NewServer(api.New(api.Options{Auth: deny, Service: newEngine(t, nil),
		MCP:      http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("MCP reached without auth") }),
		Resource: api.NewProtectedResource("https://rag.example.com/", "https://idp.example.com")}).Handler())
	defer ts.Close()
	for _, c := range []struct{ path, auth string }{
		{"/api/v1/whoami", "Bearer expired"},
		{"/mcp", "Bearer expired"},
		{"/api/v1/whoami", "bearer expired"},
		{"/api/v1/whoami", "Basic eDp5"},
		{"/api/v1/whoami", ""},
	} {
		req, err := http.NewRequest("GET", ts.URL+c.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.auth != "" {
			req.Header.Set("Authorization", c.auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		got := resp.Header.Get("WWW-Authenticate")
		want := strings.HasPrefix(strings.ToLower(c.auth), "bearer ")
		if resp.StatusCode != 401 || strings.Contains(got, `error="invalid_token"`) != want ||
			!strings.Contains(got, "resource_metadata=") || !strings.Contains(got, "scope=") {
			t.Errorf("%s %q = %d %q, invalid_token want %v", c.path, c.auth, resp.StatusCode, got, want)
		}
	}
}

// TestRootMetadataAdvertisesScopes: clients such as Claude Desktop request only
// the advertised scopes, so the root document lists them too.
func TestRootMetadataAdvertisesScopes(t *testing.T) {
	deny := func(*http.Request) (rag.Principal, error) { return rag.Principal{}, rag.ErrUnauthenticated }
	ts := httptest.NewServer(api.New(api.Options{Auth: deny, Service: newEngine(t, nil),
		Resource: api.NewProtectedResource("https://rag.example.com/", "https://idp.example.com")}).Handler())
	defer ts.Close()
	code, body := do(t, "GET", ts.URL+"/.well-known/oauth-protected-resource", "", nil)
	wantStatus(t, code, body, http.StatusOK)
	if want := `"scopes_supported":["openid","profile","email","offline_access"]`; !strings.Contains(string(body), want) {
		t.Errorf("root metadata = %s, want it to contain %s", body, want)
	}
}
