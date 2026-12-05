package auth_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/auth"
	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// unsigned builds a compact JWT with header alg and, for HS256, an HMAC keyed
// with key; for "none" the signature is empty.
func unsigned(t *testing.T, alg string, key []byte, claims map[string]any) string {
	t.Helper()
	enc := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	in := enc(map[string]string{"alg": alg, "kid": "k1"}) + "." + enc(claims)
	if alg == "none" {
		return in + "."
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(in))
	return in + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func TestAuthenticateVerifiesTokensAndMapsClaims(t *testing.T) {
	iss := authtest.New(t)
	other := authtest.New(t)
	ctx := context.Background()
	a := config.Auth{
		OIDC:   config.OIDC{Issuer: iss.URL, Audience: authtest.Audience},
		Claims: config.Claims{Groups: "realm_access.roles", GroupsPrefix: "/", GroupsMap: map[string]string{"idp-editors": "w"}, Tenant: "org"},
	}
	resolve := func(p rag.Principal) rag.Principal { p.Admin = slices.Contains(p.Groups, "admins"); return p }
	strict, err := auth.New(ctx, a, config.Tenancy{DefaultTenant: "default", RequireClaim: true}, resolve)
	if err != nil {
		t.Fatal(err)
	}
	lax, err := auth.New(ctx, a, config.Tenancy{DefaultTenant: "default"}, resolve)
	if err != nil {
		t.Fatal(err)
	}
	roles := func(g ...any) map[string]any { return map[string]any{"roles": g} }
	now := time.Now()
	base := map[string]any{"org": "acme", "realm_access": roles("/idp-editors", "r", "admins")}
	with := func(kv ...any) map[string]any {
		c := map[string]any{}
		for k, v := range base {
			c[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			c[kv[i].(string)] = kv[i+1]
		}
		return c
	}
	full := func() map[string]any {
		c := with()
		c["iss"], c["aud"], c["sub"], c["exp"] = iss.URL, authtest.Audience, "alice", now.Add(time.Hour).Unix()
		return c
	}
	for _, tc := range []struct {
		name   string
		v      *auth.Verifier
		header string
		want   error
		groups []string
		tenant rag.TenantID
		admin  bool
	}{
		{name: "valid", v: strict, header: "Bearer " + iss.Token(t, with()), groups: []string{"w", "r", "admins"}, tenant: "acme", admin: true},
		{name: "scheme is case-insensitive", v: strict, header: "bearer " + iss.Token(t, with()), groups: []string{"w", "r", "admins"}, tenant: "acme", admin: true},
		{name: "expired within clock skew", v: strict, header: "Bearer " + iss.Token(t, with("exp", now.Add(-10*time.Second).Unix())), groups: []string{"w", "r", "admins"}, tenant: "acme", admin: true},
		{name: "wildcard group claim dropped", v: strict, header: "Bearer " + iss.Token(t, with("realm_access", roles("*", "/*", "r"))), groups: []string{"r"}, tenant: "acme"},
		{name: "missing groups claim", v: strict, header: "Bearer " + iss.Token(t, with("realm_access", nil)), groups: []string{}, tenant: "acme"},
		{name: "missing tenant falls back", v: lax, header: "Bearer " + iss.Token(t, with("org", nil)), groups: []string{"w", "r", "admins"}, tenant: "default", admin: true},
		{name: "no token", v: strict, header: "", want: rag.ErrUnauthenticated},
		{name: "basic auth", v: strict, header: "Basic YTpi", want: rag.ErrUnauthenticated},
		{name: "expired", v: strict, header: "Bearer " + iss.Token(t, with("exp", now.Add(-5*time.Minute).Unix())), want: rag.ErrUnauthenticated},
		{name: "no exp", v: strict, header: "Bearer " + iss.Token(t, with("exp", nil)), want: rag.ErrUnauthenticated},
		{name: "not yet valid", v: strict, header: "Bearer " + iss.Token(t, with("nbf", now.Add(time.Hour).Unix())), want: rag.ErrUnauthenticated},
		{name: "wrong audience", v: strict, header: "Bearer " + iss.Token(t, with("aud", "someone-else")), want: rag.ErrUnauthenticated},
		{name: "wrong issuer", v: strict, header: "Bearer " + iss.Token(t, with("iss", "https://idp.example.com")), want: rag.ErrUnauthenticated},
		{name: "foreign signing key", v: strict, header: "Bearer " + other.Token(t, with("iss", iss.URL)), want: rag.ErrUnauthenticated},
		{name: "alg none", v: strict, header: "Bearer " + unsigned(t, "none", nil, full()), want: rag.ErrUnauthenticated},
		{name: "alg HS256", v: strict, header: "Bearer " + unsigned(t, "HS256", []byte("k1"), full()), want: rag.ErrUnauthenticated},
		{name: "no sub", v: strict, header: "Bearer " + iss.Token(t, with("sub", nil)), want: rag.ErrUnauthenticated},
		{name: "required tenant claim missing", v: strict, header: "Bearer " + iss.Token(t, with("org", nil)), want: rag.ErrForbidden},
		{name: "malformed tenant claim", v: lax, header: "Bearer " + iss.Token(t, with("org", 7)), want: rag.ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := http.NewRequest("GET", "http://example.com/", nil)
			if tc.header != "" {
				r.Header.Set("Authorization", tc.header)
			}
			p, err := tc.v.Authenticate(r)
			if tc.want != nil {
				if !errors.Is(err, tc.want) {
					t.Fatalf("err = %v, want %v", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if p.Subject != "alice" || p.TenantID != tc.tenant || !slices.Equal(p.Groups, tc.groups) || p.Admin != tc.admin || p.AllGroups {
				t.Fatalf("principal = %+v, want tenant %q groups %v admin %v", p, tc.tenant, tc.groups, tc.admin)
			}
		})
	}
}
