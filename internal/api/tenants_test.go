package api_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/auth"
	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/mcpserver"
	"github.com/szymonrychu/any-rag/internal/rag"
)

func TestTenantsAreSelectedByTokenGroupsAndIsolated(t *testing.T) {
	iss := authtest.New(t)
	ctx := context.Background()
	tenant := func(name string) config.TenantConfig {
		return config.TenantConfig{Name: name, Groups: []string{name}, Access: config.Access{Admins: []string{name},
			Rules: []config.AccessRule{{Collection: "*", Path: "**", Read: []string{name}, Write: []string{name}}}}}
	}
	cfg := config.Default()
	cfg.Database = config.Database{Driver: "sqlite", URL: "file:" + filepath.Join(t.TempDir(), "a.db")}
	cfg.Embedders = map[string]config.Embedder{"e": {Kind: config.EmbedderKindLocal, Model: "m"}}
	cfg.Collections = nil
	cfg.Auth = config.Auth{OIDC: config.OIDC{Issuer: iss.URL, Audience: authtest.Audience}, Claims: config.Claims{Groups: "groups"}}
	cfg.Tenancy.Tenants = []config.TenantConfig{tenant("acme"), tenant("beta")}
	gate := make(chan struct{})
	close(gate)
	e, err := engine.New(ctx, &cfg, engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) { return slowEmbedder{gate}, nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	v, err := auth.New(ctx, cfg.Auth, cfg.Tenancy, e.Resolve)
	if err != nil {
		t.Fatal(err)
	}
	mcpH := mcpserver.Handler(e, func(ctx context.Context) (rag.Principal, error) {
		if p, ok := api.PrincipalFrom(ctx); ok {
			return p, nil
		}
		return rag.Principal{}, rag.ErrUnauthenticated
	}, slog.New(slog.DiscardHandler), mcpserver.Options{})
	ts := httptest.NewServer(api.New(api.Options{Service: e, Auth: v.Authenticate, MCP: mcpH}).Handler())
	t.Cleanup(ts.Close)
	call := func(method, path string, groups []string, selected, body string, want int) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+"/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+iss.Token(t, map[string]any{"groups": groups}))
		if selected != "" {
			req.Header.Set("X-Any-Rag-Tenant", selected)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
			if !strings.HasPrefix(body, "{") {
				req.Header.Set("Content-Type", "text/markdown")
			}
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		wantStatus(t, resp.StatusCode, b, want)
	}
	acme, beta, both := []string{"acme"}, []string{"beta"}, []string{"acme", "beta"}

	for _, g := range [][]string{acme, beta} {
		call("POST", "/collections", g, "", `{"name":"docs","embedder":"e"}`, http.StatusCreated)
		call("POST", "/collections/docs/documents?path="+g[0]+".md", g, "", "# Plan\n\nThe "+g[0]+" plan.\n", http.StatusAccepted)
	}
	// Each tenant reads its own document and never the other's.
	call("GET", "/collections/docs/documents/acme.md", acme, "", "", http.StatusOK)
	call("GET", "/collections/docs/documents/beta.md", acme, "", "", http.StatusNotFound)
	call("GET", "/collections/docs/documents/beta.md", beta, "", "", http.StatusOK)
	call("GET", "/collections/docs/documents/acme.md", beta, "", "", http.StatusNotFound)
	// A caller granted both tenants works in the one it selects.
	call("GET", "/collections/docs/documents/beta.md", both, "beta", "", http.StatusOK)
	call("GET", "/collections/docs/documents/acme.md", both, "beta", "", http.StatusNotFound)
	// 403: no grant, several grants without a selection, a selection not granted.
	call("GET", "/collections", []string{"others"}, "", "", http.StatusForbidden)
	call("GET", "/collections", both, "", "", http.StatusForbidden)
	call("GET", "/collections", acme, "beta", "", http.StatusForbidden)

	// /mcp shares the principal: 403 when ambiguous, tenant-scoped with the header.
	mcpSearch := func(groups []string, selected string) (int, string) {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search","arguments":{"query":"plan"}}}`
		req, _ := http.NewRequest("POST", ts.URL+api.MCPPath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+iss.Token(t, map[string]any{"groups": groups}))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if selected != "" {
			req.Header.Set(rag.TenantHeader, selected)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, b := mcpSearch(both, ""); code != http.StatusForbidden {
		t.Fatalf("mcp ambiguous = %d, want 403; %s", code, b)
	}
	code, b := mcpSearch(both, "beta")
	if code != http.StatusOK || !strings.Contains(b, "beta.md") || strings.Contains(b, "acme.md") {
		t.Fatalf("mcp beta = %d %s, want only beta.md", code, b)
	}
}

func TestTenantsEndpointListsGrantedTenants(t *testing.T) {
	iss := authtest.New(t)
	ctx := context.Background()
	cfg := config.Default()
	cfg.Database = config.Database{Driver: "sqlite", URL: "file:" + filepath.Join(t.TempDir(), "a.db")}
	cfg.Embedders = map[string]config.Embedder{"e": {Kind: config.EmbedderKindLocal, Model: "m"}}
	cfg.Collections = nil
	cfg.Auth = config.Auth{OIDC: config.OIDC{Issuer: iss.URL, Audience: authtest.Audience}, Claims: config.Claims{Groups: "groups"}}
	cfg.Tenancy.Tenants = []config.TenantConfig{
		{Name: "default", Groups: []string{"rag-users"}},
		{Name: "mtg", Groups: []string{"rag-mtg"}},
		{Name: "other", Groups: []string{"rag-other"}},
	}
	gate := make(chan struct{})
	close(gate)
	e, err := engine.New(ctx, &cfg, engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) { return slowEmbedder{gate}, nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	get := func(defaultTenant string) string {
		t.Helper()
		tenancy := cfg.Tenancy
		tenancy.DefaultTenant = defaultTenant
		v, err := auth.New(ctx, cfg.Auth, tenancy, e.Resolve)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(api.New(api.Options{Service: e, Auth: v.Authenticate, Tenants: v.ListTenants}).Handler())
		defer ts.Close()
		req, _ := http.NewRequest("GET", ts.URL+"/api/v1/tenants", nil)
		req.Header.Set("Authorization", "Bearer "+iss.Token(t, map[string]any{"groups": []string{"rag-users", "rag-mtg"}}))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		wantStatus(t, resp.StatusCode, b, http.StatusOK)
		return strings.TrimSpace(string(b))
	}
	if got, want := get(""), `{"tenants":["default","mtg"],"default":""}`; got != want {
		t.Fatalf("no default = %s, want %s", got, want)
	}
	if got, want := get("default"), `{"tenants":["default","mtg"],"default":"default"}`; got != want {
		t.Fatalf("default configured = %s, want %s", got, want)
	}
}

func TestTenantsEmptyWithoutAnyTenant(t *testing.T) {
	iss := authtest.New(t)
	v, err := auth.New(context.Background(), config.Auth{OIDC: config.OIDC{Issuer: iss.URL, Audience: authtest.Audience}}, config.Tenancy{}, func(p rag.Principal) rag.Principal { return p })
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", "http://example.com/", nil)
	req.Header.Set("Authorization", "Bearer "+iss.Token(t, nil))
	got, def, err := v.ListTenants(req)
	if err != nil || len(got) != 0 || got == nil || def != "" {
		t.Fatalf("ListTenants = %v %q %v, want [] and no default", got, def, err)
	}
}
