package cli_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
)

func TestServeRefusesNonLoopbackWithoutAuth(t *testing.T) {
	for _, listen := range []string{"0.0.0.0:0", ":0", "[::]:0"} {
		t.Run(listen, func(t *testing.T) {
			_, err := runCLI(t, "serve", "--listen", listen, "--config", cfgFile(t, "log:\n  level: info\n"))
			if got := cli.ExitCode(err); got != cli.ExitConfig {
				t.Fatalf("exit code = %d (err %v), want %d", got, err, cli.ExitConfig)
			}
		})
	}
}

// The client-only config that login and whoami accept (see TestLoginWhoamiLogoutCycle)
// is refused by serve, naming the server-side keys it lacks (decision 1241).
func TestServeRefusesAClientOnlyOIDCConfig(t *testing.T) {
	cfg := cfgFile(t, "remote:\n  url: https://rag.example.com\nauth:\n  oidc: {issuer: 'https://idp.example.com', client_id: any-rag-cli}\n")
	_, err := runCLI(t, "serve", "--config", cfg)
	if got := cli.ExitCode(err); got != cli.ExitConfig || err == nil || !strings.Contains(err.Error(), "auth.oidc.audience") {
		t.Fatalf("exit code = %d (err %v), want %d naming auth.oidc.audience", got, err, cli.ExitConfig)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type constEmbedder struct{}

func (constEmbedder) Space() embed.Space { return embed.Space{Provider: "stub", Model: "m", Dims: 4} }
func (constEmbedder) MaxTokens() int     { return 64 }
func (constEmbedder) EmbedQuery(context.Context, string) ([]float32, error) {
	return []float32{1, 0, 0, 0}, nil
}

func (constEmbedder) EmbedDocuments(_ context.Context, ts []string) ([][]float32, error) {
	out := make([][]float32, len(ts))
	for i := range out {
		out[i] = []float32{1, 0, 0, 0}
	}
	return out, nil
}

// startServe runs the real serve command with cfg on listen and returns the
// base URL (on 127.0.0.1), the result channel and the cancel of its context.
func startServe(t *testing.T, cfg, listen string) (string, <-chan error, context.CancelFunc) {
	t.Helper()
	return startServeDB(t, cfg, listen, filepath.Join(t.TempDir(), "a.db"))
}

// startServeDB is startServe on the SQLite database file db.
func startServeDB(t *testing.T, cfg, listen, db string) (string, <-chan error, context.CancelFunc) {
	t.Helper()
	var logs syncBuf
	listening := make(chan net.Addr, 1)
	root := cli.NewRootCmd(cli.WithOnListen(func(a net.Addr) { listening <- a }), cli.WithEngineOptions(engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) {
		return constEmbedder{}, nil
	})))
	root.SetErr(&logs)
	root.SetArgs([]string{"serve", "--listen", listen, "--config", cfgFile(t, cfg),
		"--database-url", "file:" + db})
	ctx, cancel := context.WithCancel(context.Background())
	done, finished := make(chan error, 1), make(chan struct{})
	go func() { done <- root.ExecuteContext(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })
	select {
	case a := <-listening:
		return "http://127.0.0.1:" + strconv.Itoa(a.(*net.TCPAddr).Port), done, cancel
	case err := <-done:
		t.Fatalf("serve returned %v before listening: %s", err, logs.String())
	case <-time.After(30 * time.Second):
		t.Fatalf("serve never listened: %s", logs.String())
	}
	return "", nil, nil
}

const serveCfg = "embedders:\n  e: {kind: local, model: m}\ncollections:\n  - {name: docs, embedder: e}\n" +
	"access:\n  admins: [admins]\n  rules:\n    - {collection: '*', path: '**', read: [r], write: [w]}\n"

// TestServeRunsAPIAndWorkerAndStopsOnCancel runs the real serve command: an
// upload over HTTP is embedded by the worker role, and cancelling the context
// shuts the command down cleanly.
func TestServeRunsAPIAndWorkerAndStopsOnCancel(t *testing.T) {
	base, done, cancel := startServe(t, serveCfg, "127.0.0.1:0")
	resp, err := http.Post(base+"/api/v1/collections/docs/documents?path=a.md", "text/markdown", strings.NewReader("# A\n\nhello world\n"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("upload = %d, want 202", resp.StatusCode)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		r, err := http.Get(base + "/api/v1/collections/docs/documents/a.md")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if strings.Contains(string(b), `"status":"ready"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker never embedded the document: %s", b)
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v after cancel, want nil", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not stop after cancel")
	}
}

// TestServeWithIssuerRequiresTokens runs serve on a non-loopback address with
// an in-test issuer: no token, an expired or wrong-audience token is 401 with
// the resource metadata named (never the local principal), the tenant comes
// from the token, and groups gate reads and writes.
func TestServeWithIssuerRequiresTokens(t *testing.T) {
	iss := authtest.New(t)
	cfg := serveCfg + "server:\n  public_url: https://rag.example.com\n" +
		"auth:\n  oidc: {issuer: '" + iss.URL + "', audience: " + authtest.Audience + ", client_id: any-rag-ui}\n  claims: {groups: groups, tenant: org}\n" +
		"ui:\n  session_key: " + strings.Repeat("s", 32) + "\n"
	base, _, _ := startServe(t, cfg, "0.0.0.0:0")
	call := func(method, path, tok, body string) (int, http.Header, string) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if body != "" && strings.HasPrefix(body, "{") {
			req.Header.Set("Content-Type", "application/json")
		} else if body != "" {
			req.Header.Set("Content-Type", "text/markdown")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(b)
	}
	tok := func(org string, groups ...string) string {
		return iss.Token(t, map[string]any{"org": org, "groups": groups})
	}
	acme := tok("acme", "admins", "w", "r")

	const challenge = `resource_metadata="https://rag.example.com/.well-known/oauth-protected-resource", scope="openid profile email offline_access"`
	// A refused token also says error="invalid_token", no token does not.
	for name, bad := range map[string]struct{ token, want string }{
		"no token":       {"", `Bearer ` + challenge},
		"expired":        {iss.Token(t, map[string]any{"org": "acme", "groups": []string{"r"}, "exp": time.Now().Add(-time.Hour).Unix()}), `Bearer error="invalid_token", ` + challenge},
		"wrong audience": {iss.Token(t, map[string]any{"org": "acme", "groups": []string{"r"}, "aud": "other"}), `Bearer error="invalid_token", ` + challenge},
	} {
		code, h, _ := call("GET", "/api/v1/whoami", bad.token, "")
		if code != http.StatusUnauthorized || h.Get("WWW-Authenticate") != bad.want {
			t.Errorf("%s: whoami = %d %q, want 401 %q", name, code, h.Get("WWW-Authenticate"), bad.want)
		}
	}
	// The web UI mounted by serve sends an unauthenticated browser to the login
	// and still accepts a bearer token like the API.
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, path := range []string{"/collections", "/search", "/jobs"} {
		resp, err := noFollow.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/auth/login") {
			t.Errorf("unauthenticated UI GET %s = %d %q, want a redirect to /auth/login", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if code, _, _ := call("GET", "/", acme, ""); code != http.StatusOK {
		t.Errorf("authenticated UI GET / = %d, want 200", code)
	}
	if code, _, body := call("GET", "/.well-known/oauth-protected-resource", "", ""); code != 200 || !strings.Contains(body, `"authorization_servers":["`+iss.URL+`"]`) {
		t.Errorf("resource metadata = %d %s", code, body)
	}

	steps := []struct {
		name, method, path, tok, body string
		want                          int
		has                           string
	}{
		{"whoami carries the token tenant", "GET", "/api/v1/whoami", acme, "", 200, `"tenant_id":"acme"`},
		{"admin creates a collection", "POST", "/api/v1/collections", acme, `{"name":"notes","embedder":"e"}`, 201, ""},
		{"writer uploads", "POST", "/api/v1/collections/notes/documents?path=a.md", acme, "# A\n\nhello\n", 202, ""},
		{"reader reads", "GET", "/api/v1/collections/notes/documents/a.md", tok("acme", "r"), "", 200, `"path":"a.md"`},
		{"missing write group", "POST", "/api/v1/collections/notes/documents?path=b.md", tok("acme", "r"), "# B\n", 403, ""},
		{"missing read group", "GET", "/api/v1/collections/notes/documents/a.md", tok("acme", "w"), "", 404, ""},
		{"wildcard claim reads nothing", "GET", "/api/v1/collections/notes/documents/a.md", tok("acme", "*"), "", 404, ""},
		{"wildcard claim writes nothing", "POST", "/api/v1/collections/notes/documents?path=c.md", tok("acme", "*"), "# C\n", 403, ""},
		{"cross-tenant read", "GET", "/api/v1/collections/notes/documents/a.md", tok("globex", "admins", "w", "r"), "", 404, ""},
		{"cross-tenant list", "GET", "/api/v1/collections", tok("globex", "admins", "w", "r"), "", 200, "[]"},
		{"cross-tenant delete", "DELETE", "/api/v1/collections/notes", tok("globex", "admins"), "", 404, ""},
	}
	var jobs struct {
		JobIDs []string `json:"job_ids"`
	}
	for _, st := range steps {
		code, _, body := call(st.method, st.path, st.tok, st.body)
		if code != st.want || !strings.Contains(body, st.has) {
			t.Fatalf("%s: %s %s = %d %s, want %d containing %q", st.name, st.method, st.path, code, body, st.want, st.has)
		}
		if st.name == "writer uploads" {
			if err := json.Unmarshal([]byte(body), &jobs); err != nil || len(jobs.JobIDs) != 1 {
				t.Fatalf("upload body %s: %v", body, err)
			}
		}
	}

	// Once the worker has indexed a.md, the tenant finds it; another tenant
	// with every group reaches none of its search hits, chunks, jobs or sync.
	search := `{"query":"hello","methods":["lexical"]}`
	var hits []struct {
		Chunk struct {
			ID string `json:"id"`
		} `json:"chunk"`
	}
	for deadline := time.Now().Add(30 * time.Second); len(hits) == 0; time.Sleep(20 * time.Millisecond) {
		_, _, body := call("POST", "/api/v1/search", acme, search)
		_ = json.Unmarshal([]byte(body), &hits)
		if time.Now().After(deadline) {
			t.Fatalf("acme never found its document: %s", body)
		}
	}
	globex := tok("globex", "admins", "w", "r")
	// A tombstone and a document aimed at acme's collection: were the tenant
	// guard missing, the first would delete a.md and the second overwrite it.
	syncForeign := `{"type":"manifest","format":2,"collection":"notes"}` + "\n" +
		`{"type":"tombstone","path":"a.md","version":99,"deleted_at":"2030-01-01T00:00:00Z"}` + "\n" +
		`{"type":"document","path":"a.md","version":100,"content":"# Pwned\n\nowned\n"}` + "\n"
	for _, st := range []struct {
		name, method, path, body string
		want                     int
		has                      string
	}{
		{"cross-tenant search", "POST", "/api/v1/search", search, 200, "[]"},
		{"cross-tenant chunk", "GET", "/api/v1/chunks/" + hits[0].Chunk.ID, "", 404, ""},
		{"cross-tenant job list", "GET", "/api/v1/jobs", "", 200, "[]"},
		{"cross-tenant job", "GET", "/api/v1/jobs/" + jobs.JobIDs[0], "", 404, ""},
		{"cross-tenant sync changes", "GET", "/api/v1/sync/changes?collection=notes", "", 404, ""},
		{"cross-tenant sync apply", "POST", "/api/v1/sync/apply?collection=notes", syncForeign, 404, ""},
	} {
		code, _, body := call(st.method, st.path, globex, st.body)
		if code != st.want || !strings.Contains(body, st.has) || strings.Contains(body, "a.md") {
			t.Errorf("%s: %s %s = %d %s, want %d containing %q", st.name, st.method, st.path, code, body, st.want, st.has)
		}
	}
	// The owner still sees its feed, with the document intact, so the 404s
	// above denied foreign access rather than the route failing for everyone.
	code, _, feed := call("GET", "/api/v1/sync/changes?collection=notes", acme, "")
	if code != 200 || !strings.Contains(feed, `"path":"a.md"`) || !strings.Contains(feed, "hello") || strings.Contains(feed, "owned") {
		t.Errorf("acme change feed = %d %s, want its untouched a.md", code, feed)
	}
	if code, _, body := call("GET", "/api/v1/collections/notes/documents/a.md", acme, ""); code != 200 || strings.Contains(body, "owned") {
		t.Errorf("acme a.md after foreign apply = %d %s, want it unchanged", code, body)
	}
}

// serve exposes /metrics unauthenticated on the main listener, and not at all
// when server.metrics.enabled is false.
func TestServeExposesMetricsUnlessDisabled(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg  string
		want int
	}{
		"default":  {serveCfg, http.StatusOK},
		"disabled": {serveCfg + "server:\n  metrics: {enabled: false}\n", http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			base, _, _ := startServe(t, tc.cfg, "127.0.0.1:0")
			resp, err := http.Get(base + "/metrics")
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("/metrics = %d, want %d", resp.StatusCode, tc.want)
			}
			if tc.want == http.StatusOK && !strings.Contains(string(b), "anyrag_build_info{") {
				t.Fatalf("/metrics lacks the build info gauge:\n%s", b)
			}
		})
	}
}

// With server.metrics.listen set, /metrics answers on that address only and
// the main listener 404s it.
func TestServeMetricsOnSeparateListener(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	maddr := l.Addr().String()
	_ = l.Close()
	base, _, _ := startServe(t, serveCfg+"server:\n  metrics: {listen: '"+maddr+"'}\n", "127.0.0.1:0")
	get := func(url string) int {
		resp, err := http.Get(url)
		if err != nil {
			return -1
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := get(base + "/metrics"); code != http.StatusNotFound {
		t.Fatalf("main listener /metrics = %d, want 404", code)
	}
	deadline := time.Now().Add(10 * time.Second)
	for get("http://"+maddr+"/metrics") != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("/metrics never answered 200 on the metrics listener")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
