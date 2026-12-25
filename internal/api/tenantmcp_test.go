package api_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/auth"
	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
)

func TestMCPTenantPathSelectsOnlyAGrantedTenant(t *testing.T) {
	iss := authtest.New(t)
	v, err := auth.New(t.Context(),
		config.Auth{OIDC: config.OIDC{Issuer: iss.URL, Audience: authtest.Audience}, Claims: config.Claims{Groups: "groups"}},
		config.Tenancy{Tenants: []config.TenantConfig{
			{Name: "alpha", Groups: []string{"a"}},
			{Name: "beta", Groups: []string{"b"}},
			{Name: "other", Groups: []string{"c"}},
		}}, func(p rag.Principal) rag.Principal { return p })
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(api.New(api.Options{
		Auth:     v.Authenticate,
		Resource: api.NewProtectedResource("https://rag.example.com", iss.URL),
		MCP: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := api.PrincipalFrom(r.Context())
			_, _ = fmt.Fprint(w, p.TenantID)
		}),
	}).Handler())
	t.Cleanup(ts.Close)
	get := func(path, token, header string) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if header != "" {
			req.Header.Set(rag.TenantHeader, header)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b)), resp.Header.Get("WWW-Authenticate")
	}
	token := iss.Token(t, map[string]any{"groups": []string{"a", "b"}})

	if code, body, _ := get("/t/beta/mcp", token, ""); code != http.StatusOK || body != "beta" {
		t.Errorf("granted = %d %q", code, body)
	}
	if code, _, _ := get("/t/other/mcp", token, ""); code != http.StatusForbidden {
		t.Errorf("not granted = %d, want 403", code)
	}
	if code, _, _ := get("/t/beta/mcp", token, "alpha"); code != http.StatusForbidden {
		t.Errorf("header names another tenant = %d, want 403", code)
	}
	const metadata = "/.well-known/oauth-protected-resource/t/beta/mcp"
	if code, _, challenge := get("/t/beta/mcp", "", ""); code != http.StatusUnauthorized || !strings.Contains(challenge, `resource_metadata="https://rag.example.com`+metadata+`"`) {
		t.Errorf("no token = %d %q", code, challenge)
	}
	if code, body, _ := get(metadata, "", ""); code != http.StatusOK || !strings.Contains(body, `"resource":"https://rag.example.com/t/beta/mcp"`) {
		t.Errorf("metadata = %d %s", code, body)
	}
}
