package api_test

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/auth"
	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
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
	ts := newTestServer(t, e, v.Authenticate)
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
}
