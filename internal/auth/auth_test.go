package auth_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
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
		reason string // the rag.Unauthenticated reason when want is ErrUnauthenticated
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
		{name: "tenant claim at the length cap", v: strict, header: "Bearer " + iss.Token(t, with("org", strings.Repeat("a", 64))), groups: []string{"w", "r", "admins"}, tenant: rag.TenantID(strings.Repeat("a", 64)), admin: true},
		{name: "no token", v: strict, header: "", want: rag.ErrUnauthenticated, reason: "missing token"},
		{name: "basic auth", v: strict, header: "Basic YTpi", want: rag.ErrUnauthenticated, reason: "missing token"},
		{name: "not a jwt", v: strict, header: "Bearer abc", want: rag.ErrUnauthenticated, reason: "malformed token"},
		{name: "expired", v: strict, header: "Bearer " + iss.Token(t, with("exp", now.Add(-5*time.Minute).Unix())), want: rag.ErrUnauthenticated, reason: "expired"},
		{name: "no exp", v: strict, header: "Bearer " + iss.Token(t, with("exp", nil)), want: rag.ErrUnauthenticated, reason: "expired"},
		{name: "not yet valid", v: strict, header: "Bearer " + iss.Token(t, with("nbf", now.Add(time.Hour).Unix())), want: rag.ErrUnauthenticated, reason: "not yet valid"},
		{name: "wrong audience", v: strict, header: "Bearer " + iss.Token(t, with("aud", "someone-else")), want: rag.ErrUnauthenticated, reason: "bad audience"},
		{name: "wrong issuer", v: strict, header: "Bearer " + iss.Token(t, with("iss", "https://idp.example.com")), want: rag.ErrUnauthenticated, reason: "bad issuer"},
		{name: "foreign signing key", v: strict, header: "Bearer " + other.Token(t, with("iss", iss.URL)), want: rag.ErrUnauthenticated, reason: "bad signature"},
		{name: "alg none", v: strict, header: "Bearer " + unsigned(t, "none", nil, full()), want: rag.ErrUnauthenticated, reason: "unsupported algorithm"},
		{name: "alg HS256", v: strict, header: "Bearer " + unsigned(t, "HS256", []byte("k1"), full()), want: rag.ErrUnauthenticated, reason: "unsupported algorithm"},
		{name: "no sub", v: strict, header: "Bearer " + iss.Token(t, with("sub", nil)), want: rag.ErrUnauthenticated, reason: "missing subject"},
		{name: "required tenant claim missing", v: strict, header: "Bearer " + iss.Token(t, with("org", nil)), want: rag.ErrForbidden},
		{name: "malformed tenant claim", v: lax, header: "Bearer " + iss.Token(t, with("org", 7)), want: rag.ErrForbidden},
		{name: "tenant claim with invalid characters", v: lax, header: "Bearer " + iss.Token(t, with("org", "Acme Corp/../x")), want: rag.ErrForbidden},
		{name: "tenant claim too long", v: lax, header: "Bearer " + iss.Token(t, with("org", strings.Repeat("a", 65))), want: rag.ErrForbidden},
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
				var ue rag.Unauthenticated
				if tc.reason != "" && (!errors.As(err, &ue) || ue.Reason != tc.reason) {
					t.Fatalf("err = %v, want reason %q", err, tc.reason)
				}
				for _, leak := range []string{"someone-else", "idp.example.com", "Acme Corp", "alice", iss.URL} {
					if strings.Contains(err.Error(), leak) {
						t.Fatalf("err %q carries the token or claim value %q", err, leak)
					}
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

func TestNewFailsWithinTheHTTPTimeoutOnAHungIssuer(t *testing.T) {
	release := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(hung.Close)
	t.Cleanup(func() { close(release) })
	start := time.Now()
	_, err := auth.New(context.Background(), config.Auth{OIDC: config.OIDC{Issuer: hung.URL, Audience: authtest.Audience}},
		config.Tenancy{DefaultTenant: "default"}, func(p rag.Principal) rag.Principal { return p }, auth.WithHTTPTimeout(100*time.Millisecond))
	if err == nil {
		t.Fatal("New succeeded against a hung discovery endpoint")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("New took %v, want it bounded by the HTTP timeout", d)
	}
}

// clock is a settable test clock.
type clock struct{ t atomic.Int64 }

func (c *clock) now() time.Time { return time.Unix(0, c.t.Load()) }

func newClock() *clock {
	c := &clock{}
	c.t.Store(time.Now().UnixNano())
	return c
}

func TestClockSkewIsSymmetric(t *testing.T) {
	iss := authtest.New(t)
	c := newClock()
	v, err := auth.New(context.Background(), config.Auth{OIDC: config.OIDC{Issuer: iss.URL, Audience: authtest.Audience}},
		config.Tenancy{DefaultTenant: "default"}, func(p rag.Principal) rag.Principal { return p }, auth.WithClock(c.now))
	if err != nil {
		t.Fatal(err)
	}
	now := c.now()
	at := func(d time.Duration) int64 { return now.Add(d).Unix() }
	for _, tc := range []struct {
		name   string
		claims map[string]any
		reason string
	}{
		{"exp 29s ago", map[string]any{"exp": at(-29 * time.Second)}, ""},
		{"exp 31s ago", map[string]any{"exp": at(-31 * time.Second)}, "expired"},
		{"nbf 29s ahead", map[string]any{"nbf": at(29 * time.Second)}, ""},
		{"nbf 31s ahead", map[string]any{"nbf": at(31 * time.Second)}, "not yet valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := http.NewRequest("GET", "http://example.com/", nil)
			r.Header.Set("Authorization", "Bearer "+iss.Token(t, tc.claims))
			_, err := v.Authenticate(r)
			var ue rag.Unauthenticated
			switch {
			case tc.reason == "" && err != nil:
				t.Fatalf("err = %v, want accepted", err)
			case tc.reason != "" && (!errors.As(err, &ue) || ue.Reason != tc.reason):
				t.Fatalf("err = %v, want reason %q", err, tc.reason)
			}
		})
	}
}

// countKeys counts the requests that are not discovery (the JWKS fetches).
type countKeys struct{ n atomic.Int32 }

func (c *countKeys) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Path, "/.well-known/openid-configuration") {
		c.n.Add(1)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestKeyRefetchesAreFlooredPerInterval(t *testing.T) {
	iss, other := authtest.New(t), authtest.New(t)
	c, keys := newClock(), &countKeys{}
	v, err := auth.New(context.Background(), config.Auth{OIDC: config.OIDC{Issuer: iss.URL, Audience: authtest.Audience}},
		config.Tenancy{DefaultTenant: "default"}, func(p rag.Principal) rag.Principal { return p }, auth.WithClock(c.now), auth.WithTransport(keys))
	if err != nil {
		t.Fatal(err)
	}
	call := func(tok string) error {
		r, _ := http.NewRequest("GET", "http://example.com/", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		_, err := v.Authenticate(r)
		return err
	}
	if err := call(iss.Token(t, nil)); err != nil {
		t.Fatal(err)
	}
	// A forged signature under the known kid makes go-oidc refetch the key set
	// every time; within the floor the issuer is not asked again.
	forged := other.Token(t, map[string]any{"iss": iss.URL})
	for range 5 {
		if err := call(forged); !errors.Is(err, rag.ErrUnauthenticated) {
			t.Fatalf("forged token: err = %v, want unauthenticated", err)
		}
	}
	if n := keys.n.Load(); n != 1 {
		t.Fatalf("key set fetched %d times within the floor, want 1", n)
	}
	c.t.Add(int64(auth.KeyRefetchFloor + time.Second))
	if err := call(forged); !errors.Is(err, rag.ErrUnauthenticated) {
		t.Fatalf("forged token: err = %v, want unauthenticated", err)
	}
	if n := keys.n.Load(); n != 2 {
		t.Fatalf("key set fetched %d times after the floor, want 2", n)
	}
	if err := call(iss.Token(t, nil)); err != nil {
		t.Fatal(err)
	}
}
