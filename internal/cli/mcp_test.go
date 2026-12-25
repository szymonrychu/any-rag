package cli_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/szymonrychu/any-rag/internal/auth/authtest"
)

// mcpCall calls a tool and decodes its structured result into out; it
// returns the error text of a tool error ("" on success).
func mcpCall(t *testing.T, s *mcp.ClientSession, name string, args map[string]any, out any) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.IsError {
		if len(res.Content) == 0 {
			return "error"
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	if out != nil {
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s: decode %s: %v", name, b, err)
		}
	}
	return ""
}

type mcpHits struct {
	Hits []struct {
		ID   string `json:"id"`
		Path string `json:"path"`
		Text string `json:"text"`
	} `json:"hits"`
}

// mcpScenario runs the tools a writer uses end to end: ingest (waiting),
// search, get_document, get_chunk, job_status, list_collections, delete.
func mcpScenario(t *testing.T, s *mcp.ClientSession, col string) {
	t.Helper()
	ctx := context.Background()
	tl, err := s.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tl.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if want := []string{"delete_document", "find_by_meta", "get_chunk", "get_document", "graph", "ingest", "job_status", "link", "links", "list_collections", "search", "set_meta", "unlink"}; !slices.Equal(names, want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}
	var ing struct {
		JobIDs []string `json:"job_ids"`
	}
	if e := mcpCall(t, s, "ingest", map[string]any{"collection": col, "path": "zoo/giraffe.md", "content": "# Giraffe\n\nThe giraffe eats acacia leaves.\n", "wait": true}, &ing); e != "" || len(ing.JobIDs) != 1 {
		t.Fatalf("ingest = %+v %q", ing, e)
	}
	var hits mcpHits
	if e := mcpCall(t, s, "search", map[string]any{"query": "giraffe acacia", "collections": []string{col}, "methods": []string{"lexical"}}, &hits); e != "" || len(hits.Hits) == 0 || hits.Hits[0].Path != "zoo/giraffe.md" {
		t.Fatalf("search = %+v %q", hits, e)
	}
	var brief struct {
		Hits []struct {
			Part  int `json:"part"`
			Parts int `json:"parts"`
		}
	}
	if e := mcpCall(t, s, "search", map[string]any{"query": "giraffe acacia", "collections": []string{col}, "methods": []string{"lexical"}, "brief": true}, &brief); e != "" || len(brief.Hits) == 0 || brief.Hits[0].Part != 1 || brief.Hits[0].Parts != 1 {
		t.Fatalf("brief search = %+v %q, want part 1 of 1", brief, e)
	}
	var doc struct{ Status string }
	if e := mcpCall(t, s, "get_document", map[string]any{"collection": col, "path": "zoo/giraffe.md"}, &doc); e != "" || doc.Status != "ready" {
		t.Fatalf("get_document = %+v %q", doc, e)
	}
	if !strings.Contains(hits.Hits[0].Text, "acacia") {
		t.Fatalf("hit text = %q", hits.Hits[0].Text)
	}
	var chunk struct{ Text string }
	if e := mcpCall(t, s, "get_chunk", map[string]any{"id": hits.Hits[0].ID}, &chunk); e != "" || !strings.Contains(chunk.Text, "acacia") {
		t.Fatalf("get_chunk = %+v %q", chunk, e)
	}
	var job struct{ Status string }
	if e := mcpCall(t, s, "job_status", map[string]any{"id": ing.JobIDs[0]}, &job); e != "" || job.Status != "done" {
		t.Fatalf("job_status = %+v %q", job, e)
	}
	var cols struct{ Collections []struct{ Name string } }
	if e := mcpCall(t, s, "list_collections", nil, &cols); e != "" || len(cols.Collections) == 0 || cols.Collections[0].Name != col {
		t.Fatalf("list_collections = %+v %q", cols, e)
	}
	// A long document cannot be overwritten without the hash of its last part,
	// also at a path the server's router would rewrite.
	long := "# Long\n\n" + strings.Repeat("the okapi hides in the forest. ", 3000) + "Done.\n"
	for _, path := range []string{"zoo/okapi.md", "zoo//okapi.md", "zoo/../okapi.md"} {
		if e := mcpCall(t, s, "ingest", map[string]any{"collection": col, "path": path, "content": long, "wait": true}, nil); e != "" {
			t.Fatalf("ingest %s: %q", path, e)
		}
		short := map[string]any{"collection": col, "path": path, "content": "# Short\n"}
		if e := mcpCall(t, s, "ingest", short, nil); !strings.Contains(e, "does not fit one get_document answer") {
			t.Fatalf("ingest over %s without base_hash = %q, want a refusal", path, e)
		}
		var page struct {
			Content    string `json:"content"`
			NextCursor string `json:"next_cursor"`
			BaseHash   string `json:"base_hash"`
		}
		read, args := "", map[string]any{"collection": col, "path": path, "content": true}
		for more := true; more; more = page.NextCursor != "" {
			page.NextCursor = ""
			if e := mcpCall(t, s, "get_document", args, &page); e != "" {
				t.Fatalf("get_document %s: %q", path, e)
			}
			read += page.Content
			args["cursor"] = page.NextCursor
		}
		if read != long || page.BaseHash == "" {
			t.Fatalf("read %d of %d bytes of %s, base_hash %q", len(read), len(long), path, page.BaseHash)
		}
		short["base_hash"] = page.BaseHash
		if e := mcpCall(t, s, "ingest", short, nil); e != "" {
			t.Fatalf("ingest over %s with base_hash: %q", path, e)
		}
		if e := mcpCall(t, s, "delete_document", map[string]any{"collection": col, "path": path}, nil); e != "" {
			t.Fatalf("delete_document %s: %q", path, e)
		}
	}
	for _, bad := range []map[string]any{
		{"query": ""},
		{"query": strings.Repeat("q", 5000)},
		{"query": "x", "limit": -1},
		{"query": "x", "methods": []string{"fuzzy"}},
	} {
		if e := mcpCall(t, s, "search", bad, nil); e == "" {
			t.Errorf("search %v accepted, want an input error", bad)
		}
	}
	if e := mcpCall(t, s, "delete_document", map[string]any{"collection": col, "path": "zoo/giraffe.md"}, nil); e != "" {
		t.Fatalf("delete_document: %q", e)
	}
	hits = mcpHits{}
	if e := mcpCall(t, s, "search", map[string]any{"query": "giraffe acacia", "collections": []string{col}, "methods": []string{"lexical"}}, &hits); e != "" || len(hits.Hits) != 0 {
		t.Fatalf("search after delete_document = %+v %q, want no hits", hits, e)
	}
}

type bearer struct{ tok string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.tok)
	return http.DefaultTransport.RoundTrip(r)
}

func connectHTTP(t *testing.T, endpoint, tok string) (*mcp.ClientSession, error) {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	tr := &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: bearer{tok}}, MaxRetries: -1}
	s, err := c.Connect(context.Background(), tr, nil)
	if err == nil {
		t.Cleanup(func() { _ = s.Close() })
	}
	return s, err
}

// MCP over streamable HTTP sits behind the same token check as the API, for
// every role set that serves it: no token is 401 naming the resource
// metadata, the tenant comes from the token and write tools need a write group.
func TestMCPOverHTTPRequiresTokensAndEnforcesTenantAndACL(t *testing.T) {
	for _, roles := range []string{"api,mcp,ui,worker", "mcp,worker"} {
		t.Run(roles, func(t *testing.T) {
			iss := authtest.New(t)
			cfg := serveCfg + "server:\n  public_url: https://rag.example.com\n  roles: [" + roles + "]\n" +
				"auth:\n  oidc: {issuer: '" + iss.URL + "', audience: " + authtest.Audience + ", client_id: any-rag-ui}\n  claims: {groups: groups, tenant: org}\n" +
				"ui:\n  session_key: " + strings.Repeat("s", 32) + "\n"
			base, _, _ := startServe(t, cfg, "0.0.0.0:0")
			endpoint := base + "/mcp"

			for _, m := range []struct{ method, body string }{
				{http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`},
				{http.MethodGet, ""},
				{http.MethodDelete, ""},
			} {
				req, err := http.NewRequest(m.method, endpoint, strings.NewReader(m.body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != `Bearer resource_metadata="https://rag.example.com/.well-known/oauth-protected-resource/mcp", scope="openid profile email"` {
					t.Fatalf("%s /mcp without a token = %d %q, want 401 naming the /mcp resource metadata", m.method, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
				}
			}
			expired := iss.Token(t, map[string]any{"groups": []string{"r"}, "exp": time.Now().Add(-time.Hour).Unix()})
			if _, err := connectHTTP(t, endpoint, expired); err == nil {
				t.Fatal("MCP client connected with an expired token")
			}

			writer, err := connectHTTP(t, endpoint, iss.Token(t, map[string]any{"groups": []string{"w", "r"}}))
			if err != nil {
				t.Fatal(err)
			}
			mcpScenario(t, writer, "docs")
			if e := mcpCall(t, writer, "ingest", map[string]any{"collection": "docs", "path": "keep.md", "content": "# Keep\n\nzebra stripes\n", "wait": true}, nil); e != "" {
				t.Fatal(e)
			}

			reader, err := connectHTTP(t, endpoint, iss.Token(t, map[string]any{"groups": []string{"r"}}))
			if err != nil {
				t.Fatal(err)
			}
			if e := mcpCall(t, reader, "ingest", map[string]any{"collection": "docs", "path": "r.md", "content": "# R\n"}, nil); e != "forbidden" {
				t.Errorf("reader ingest = %q, want forbidden", e)
			}
			if e := mcpCall(t, reader, "delete_document", map[string]any{"collection": "docs", "path": "keep.md"}, nil); e != "forbidden" {
				t.Errorf("reader delete_document = %q, want forbidden", e)
			}

			other, err := connectHTTP(t, endpoint, iss.Token(t, map[string]any{"org": "acme", "groups": []string{"admins", "w", "r"}}))
			if err != nil {
				t.Fatal(err)
			}
			var cols struct{ Collections []struct{ Name string } }
			if e := mcpCall(t, other, "list_collections", nil, &cols); e != "" || len(cols.Collections) != 0 {
				t.Errorf("other tenant list_collections = %+v %q, want none", cols, e)
			}
			var hits mcpHits
			e := mcpCall(t, other, "search", map[string]any{"query": "zebra stripes", "methods": []string{"lexical"}}, &hits)
			if e == "" && len(hits.Hits) != 0 {
				t.Errorf("other tenant search found %+v", hits)
			}
			if e := mcpCall(t, other, "get_document", map[string]any{"collection": "docs", "path": "keep.md"}, nil); e != "not found" {
				t.Errorf("other tenant get_document = %q, want not found", e)
			}
		})
	}
}

// buildBinary builds cmd/any-rag once per test.
func buildBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "any-rag")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, "../../cmd/any-rag")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

// connectStdio starts `any-rag mcp` and connects an MCP client to it; the
// returned func closes the session, waits for the process and returns every
// byte it wrote to stdout.
func connectStdio(t *testing.T, bin, cfg string, env ...string) (*mcp.ClientSession, func() []byte) {
	t.Helper()
	cmd := exec.Command(bin, "mcp", "--config", cfg)
	cmd.Env = append(os.Environ(), env...)
	var stderr syncBuf
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	tr := &mcp.IOTransport{Reader: io.NopCloser(io.TeeReader(stdout, &raw)), Writer: stdin}
	s, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), tr, nil)
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("connect: %v\n%s", err, stderr.String())
	}
	return s, func() []byte {
		_ = s.Close()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("any-rag mcp exited with %v: %s", err, stderr.String())
			}
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatal("any-rag mcp did not exit after stdin closed")
		}
		return raw.Bytes()
	}
}

// assertOnlyProtocol fails on any stdout line that is not a JSON-RPC message.
func assertOnlyProtocol(t *testing.T, out []byte) {
	t.Helper()
	if len(out) == 0 {
		t.Fatal("no stdout at all")
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(nil, 64<<20)
	for sc.Scan() {
		var m struct {
			JSONRPC string `json:"jsonrpc"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil || m.JSONRPC != "2.0" {
			t.Fatalf("stray stdout line: %q", sc.Text())
		}
	}
}

// TestE2EMCPStdio drives the built binary over stdio with a go-sdk client:
// locally on its own database and, with remote.url set, through a remote
// whose token (not the local principal) decides what the tools may do. Stdout
// carries nothing but protocol messages.
func TestE2EMCPStdio(t *testing.T) {
	bin := buildBinary(t)
	t.Run("local", func(t *testing.T) {
		dir := t.TempDir()
		cfg := filepath.Join(dir, "c.yaml")
		body := fmt.Sprintf("log:\n  level: debug\ndatabase:\n  driver: sqlite\n  url: %s\nembedders:\n  stub: {kind: openai, base_url: %s, model: m, dimensions: 8}\n"+
			"collections:\n  - {name: notes, embedder: stub}\naccess:\n  rules:\n    - {collection: '*', path: '**', read: [eng], write: [eng]}\n",
			"file:"+filepath.ToSlash(filepath.Join(dir, "a.db")), embedStub(t))
		if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		s, stop := connectStdio(t, bin, cfg)
		mcpScenario(t, s, "notes")
		assertOnlyProtocol(t, stop())
	})
	t.Run("remote", func(t *testing.T) {
		iss := authtest.New(t)
		base, _, _ := startServe(t, serveCfg+"server:\n  public_url: https://rag.example.com\n"+
			"auth:\n  oidc: {issuer: '"+iss.URL+"', audience: "+authtest.Audience+", client_id: any-rag-ui}\n  claims: {groups: groups, tenant: org}\n"+
			"ui:\n  session_key: "+strings.Repeat("s", 32)+"\n", "0.0.0.0:0")
		// The local principal with every group must not widen what the token allows.
		cfg := cfgFile(t, "log:\n  level: debug\nremote:\n  url: "+base+"\nlocal:\n  principal: {subject: root, groups: ['*']}\n")
		s, stop := connectStdio(t, bin, cfg, "ANY_RAG_REMOTE__TOKEN="+iss.Token(t, map[string]any{"groups": []string{"w", "r"}}))
		mcpScenario(t, s, "docs")
		assertOnlyProtocol(t, stop())

		s, stop = connectStdio(t, bin, cfg, "ANY_RAG_REMOTE__TOKEN="+iss.Token(t, map[string]any{"groups": []string{"r"}}))
		if e := mcpCall(t, s, "ingest", map[string]any{"collection": "docs", "path": "r.md", "content": "# R\n"}, nil); e != "forbidden" {
			t.Errorf("reader ingest over the remote = %q, want forbidden", e)
		}
		assertOnlyProtocol(t, stop())
	})
}

// TestE2EMCPStdioDrainsAtEOF pipes every request at once and closes stdin
// right away, as `printf ... | any-rag mcp` does: each request read before EOF
// still gets its response, slow tool calls included, and the exit code is 0.
func TestE2EMCPStdioDrainsAtEOF(t *testing.T) {
	bin := buildBinary(t)
	target, err := url.Parse(embedStub(t))
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Second)
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(slow.Close)
	dir := t.TempDir()
	cfg := cfgFile(t, fmt.Sprintf("database:\n  driver: sqlite\n  url: %s\nembedders:\n  stub: {kind: openai, base_url: %s, model: m, dimensions: 8}\n"+
		"collections:\n  - {name: notes, embedder: stub}\naccess:\n  rules:\n    - {collection: '*', path: '**', read: [eng], write: [eng]}\n",
		"file:"+filepath.ToSlash(filepath.Join(dir, "a.db")), slow.URL))
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ingest","arguments":{"collection":"notes","path":"a.md","content":"# A\n\nzebra stripes\n","wait":true}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search","arguments":{"query":"zebra","methods":["vector"]}}}`,
	}, "\n") + "\n"
	cmd := exec.Command(bin, "mcp", "--config", cfg)
	cmd.Stdin = strings.NewReader(in)
	var stderr syncBuf
	cmd.Stderr = &stderr
	done := make(chan struct{})
	var out []byte
	go func() { out, err = cmd.Output(); close(done) }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("any-rag mcp did not exit after stdin closed")
	}
	if err != nil {
		t.Fatalf("any-rag mcp: %v\n%s", err, stderr.String())
	}
	assertOnlyProtocol(t, out)
	got := map[int]bool{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(nil, 64<<20)
	for sc.Scan() {
		var m struct {
			ID     int             `json:"id"`
			Error  json.RawMessage `json:"error"`
			Result struct {
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		_ = json.Unmarshal(sc.Bytes(), &m)
		if m.Error != nil || m.Result.IsError {
			t.Errorf("response %d failed: %s", m.ID, sc.Text())
		}
		got[m.ID] = true
	}
	for id := 1; id <= 4; id++ {
		if !got[id] {
			t.Errorf("no response to request %d; stdout:\n%s\nstderr:\n%s", id, out, stderr.String())
		}
	}
}
