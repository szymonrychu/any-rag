package web_test

import (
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

func startViews(t *testing.T, authn api.Authenticator) string {
	t.Helper()
	ts := httptest.NewServer(web.NewViews(web.Options{Auth: authn, Log: slog.New(slog.DiscardHandler)}))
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
