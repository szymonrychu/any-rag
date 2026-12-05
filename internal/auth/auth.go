// Package auth is the OIDC resource server: it verifies bearer tokens against
// the configured issuer and maps their claims to a rag.Principal.
package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// ClockSkew is how far exp may lie in the past and nbf in the future for a
// token to still be accepted.
const ClockSkew = 30 * time.Second

// HTTPTimeout bounds every request to the issuer (discovery and key fetches).
const HTTPTimeout = 10 * time.Second

// KeyRefetchFloor is the least time between two key set fetches: go-oidc
// refetches on every unknown kid or bad signature, so without a floor each
// forged token would cost a request to the issuer.
const KeyRefetchFloor = 30 * time.Second

// SigningAlgs is the algorithm allowlist: asymmetric only, so "none" and
// HS* (an HMAC keyed with the public key) never verify.
var SigningAlgs = []string{
	oidc.RS256, oidc.RS384, oidc.RS512,
	oidc.ES256, oidc.ES384, oidc.ES512,
	oidc.PS256, oidc.PS384, oidc.PS512, oidc.EdDSA,
}

// tenantRe is the tenant claim shape: the lowercase [a-z0-9_-] of config
// names, at most 64 characters.
var tenantRe = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// Verifier authenticates requests by their bearer token.
type Verifier struct {
	v       *oidc.IDTokenVerifier
	claims  config.Claims
	tenancy config.Tenancy
	resolve func(rag.Principal) rag.Principal
	now     func() time.Time
}

type options struct {
	timeout   time.Duration
	now       func() time.Time
	transport http.RoundTripper
}

// Option tunes New.
type Option func(*options)

// WithHTTPTimeout replaces HTTPTimeout.
func WithHTTPTimeout(d time.Duration) Option { return func(o *options) { o.timeout = d } }

// WithClock replaces time.Now for token times and the key refetch floor.
func WithClock(now func() time.Time) Option { return func(o *options) { o.now = now } }

// WithTransport replaces http.DefaultTransport for requests to the issuer.
func WithTransport(rt http.RoundTripper) Option { return func(o *options) { o.transport = rt } }

// New discovers the issuer of a (its discovery document must name the same
// issuer) and builds a verifier that requires a.OIDC.Audience in aud.
// resolve sets the Admin flag from access.admins. Every request to the issuer
// is bounded by HTTPTimeout; ctx bounds discovery.
func New(ctx context.Context, a config.Auth, t config.Tenancy, resolve func(rag.Principal) rag.Principal, opts ...Option) (*Verifier, error) {
	o := options{timeout: HTTPTimeout, now: time.Now, transport: http.DefaultTransport}
	for _, opt := range opts {
		opt(&o)
	}
	floor := &keysFloor{next: o.transport, now: o.now}
	ctx = oidc.ClientContext(ctx, &http.Client{Timeout: o.timeout, Transport: floor})
	p, err := oidc.NewProvider(ctx, a.OIDC.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	var d struct {
		JWKS string `json:"jwks_uri"`
	}
	if err := p.Claims(&d); err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	floor.url = d.JWKS
	// The key set keeps ctx for its background fetches, client included.
	v := p.VerifierContext(ctx, &oidc.Config{
		ClientID:             a.OIDC.Audience,
		SupportedSigningAlgs: SigningAlgs,
		SkipExpiryCheck:      true, // exp and nbf are checked with a symmetric ClockSkew
	})
	return &Verifier{v: v, claims: a.Claims, tenancy: t, resolve: resolve, now: o.now}, nil
}

func unauthenticated(reason string) error { return rag.Unauthenticated{Reason: reason} }

// Authenticate is an api.Authenticator: a missing or invalid token is a
// rag.Unauthenticated naming the reason category, a token without a required
// or with a malformed tenant claim rag.ErrForbidden. No error carries token or
// claim values.
func (v *Verifier) Authenticate(r *http.Request) (rag.Principal, error) {
	scheme, raw, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || raw == "" {
		return rag.Principal{}, unauthenticated("missing token")
	}
	if _, err := jose.ParseSigned(raw, algs()); err != nil {
		var alg *jose.ErrUnexpectedSignatureAlgorithm
		if errors.As(err, &alg) {
			return rag.Principal{}, unauthenticated("unsupported algorithm")
		}
		return rag.Principal{}, unauthenticated("malformed token")
	}
	tok, err := v.v.Verify(r.Context(), raw)
	if err != nil {
		return rag.Principal{}, unauthenticated(reason(err))
	}
	var claims map[string]any
	if err := tok.Claims(&claims); err != nil {
		return rag.Principal{}, unauthenticated("malformed token")
	}
	now := v.now()
	if tok.Expiry.IsZero() || now.After(tok.Expiry.Add(ClockSkew)) {
		return rag.Principal{}, unauthenticated("expired")
	}
	if nbf, ok := claims["nbf"].(float64); ok && time.Unix(int64(nbf), 0).After(now.Add(ClockSkew)) {
		return rag.Principal{}, unauthenticated("not yet valid")
	}
	if tok.Subject == "" {
		return rag.Principal{}, unauthenticated("missing subject")
	}
	tenant := v.tenancy.DefaultTenant
	if v.claims.Tenant != "" {
		c := lookup(claims, v.claims.Tenant)
		s, _ := c.(string)
		switch {
		case tenantRe.MatchString(s):
			tenant = s
		case c != nil || v.tenancy.RequireClaim:
			// A malformed claim never falls back to the shared default tenant.
			return rag.Principal{}, fmt.Errorf("%w: tenant claim %q is missing or not [a-z0-9_-]{1,64}", rag.ErrForbidden, v.claims.Tenant)
		}
	}
	// AllGroups stays false: only the local loader grants the wildcard.
	return v.resolve(rag.Principal{Subject: tok.Subject, TenantID: rag.TenantID(tenant), Groups: v.groups(claims)}), nil
}

func algs() []jose.SignatureAlgorithm {
	out := make([]jose.SignatureAlgorithm, len(SigningAlgs))
	for i, a := range SigningAlgs {
		out[i] = jose.SignatureAlgorithm(a)
	}
	return out
}

// reason maps a go-oidc verification error to its category. go-oidc has no
// typed errors for these, so the match is on its message prefixes.
func reason(err error) string {
	msg := err.Error()
	switch {
	case strings.HasPrefix(msg, "oidc: id token issued by a different provider"):
		return "bad issuer"
	case strings.HasPrefix(msg, "oidc: expected audience"):
		return "bad audience"
	case strings.HasPrefix(msg, "failed to verify signature"):
		return "bad signature"
	case strings.HasPrefix(msg, "oidc: malformed jwt"), strings.HasPrefix(msg, "oidc: failed to unmarshal claims"):
		return "malformed token"
	default:
		return "invalid token"
	}
}

// groups reads the groups claim (a list of strings or one string), strips
// the prefix, applies the map and drops the reserved wildcard and empty names.
func (v *Verifier) groups(claims map[string]any) []string {
	var names []string
	switch g := lookup(claims, v.claims.Groups).(type) {
	case string:
		names = []string{g}
	case []any:
		for _, x := range g {
			if s, ok := x.(string); ok {
				names = append(names, s)
			}
		}
	}
	out := []string{}
	for _, n := range names {
		n = strings.TrimPrefix(n, v.claims.GroupsPrefix)
		if m, ok := v.claims.GroupsMap[n]; ok {
			n = m
		}
		if n != "" && n != rag.WildcardGroup {
			out = append(out, n)
		}
	}
	return out
}

// lookup returns the claim named path, else follows path as dot-separated
// object keys (realm_access.roles); nil when absent.
func lookup(claims map[string]any, path string) any {
	if path == "" {
		return nil
	}
	if v, ok := claims[path]; ok {
		return v
	}
	var cur any = claims
	for seg := range strings.SplitSeq(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[seg]
	}
	return cur
}

// keysFloor answers requests for the key set url from memory while the last
// successful fetch is younger than KeyRefetchFloor; other requests pass.
type keysFloor struct {
	next http.RoundTripper
	now  func() time.Time
	url  string

	mu   sync.Mutex
	at   time.Time
	resp []byte
	hdr  http.Header
}

func (f *keysFloor) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.url == "" || r.URL.String() != f.url {
		return f.next.RoundTrip(r)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resp == nil || f.now().Sub(f.at) >= KeyRefetchFloor {
		resp, err := f.next.RoundTrip(r)
		if err != nil || resp.StatusCode != http.StatusOK {
			return resp, err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		f.at, f.resp, f.hdr = f.now(), body, resp.Header
	}
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: f.hdr.Clone(),
		Body: io.NopCloser(bytes.NewReader(f.resp)), ContentLength: int64(len(f.resp)), Request: r}, nil
}
