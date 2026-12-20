// Package auth is the OIDC resource server: it verifies bearer tokens against
// the configured issuer and maps their claims to a rag.Principal.
package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// joseAlgs is SigningAlgs for go-jose, built once.
var joseAlgs = func() []jose.SignatureAlgorithm {
	out := make([]jose.SignatureAlgorithm, len(SigningAlgs))
	for i, a := range SigningAlgs {
		out[i] = jose.SignatureAlgorithm(a)
	}
	return out
}()

// Verifier authenticates requests by their bearer token.
type Verifier struct {
	v        *oidc.IDTokenVerifier
	issuer   string
	audience string
	claims   config.Claims
	tenancy  atomic.Pointer[config.Tenancy]
	resolve  func(rag.Principal) rag.Principal
	now      func() time.Time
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
	ver := &Verifier{v: v, issuer: a.OIDC.Issuer, audience: a.OIDC.Audience, claims: a.Claims, resolve: resolve, now: o.now}
	ver.tenancy.Store(&t)
	return ver, nil
}

// SetTenants replaces tenancy.tenants with the declared tenants plus those the
// projects feed added; requests after it see the new list.
func (v *Verifier) SetTenants(tenants []config.TenantConfig) {
	t := *v.tenancy.Load()
	t.Tenants = tenants
	v.tenancy.Store(&t)
}

func unauthenticated(reason string) error { return rag.Unauthenticated{Reason: reason} }

// Authenticate is an api.Authenticator: Identify, then the tenant selected by
// the request and the admin resolution.
func (v *Verifier) Authenticate(r *http.Request) (rag.Principal, error) {
	p, err := v.Identify(r)
	if err != nil {
		return rag.Principal{}, err
	}
	if p, err = v.Select(p, r.Header.Get(rag.TenantHeader)); err != nil {
		return rag.Principal{}, err
	}
	return v.resolve(p), nil
}

func (v *Verifier) ListTenants(r *http.Request) ([]string, string, error) {
	p, err := v.Identify(r)
	if err != nil {
		return nil, "", err
	}
	granted := []string{}
	t := v.tenancy.Load()
	if len(t.Tenants) == 0 && p.TenantID != "" {
		granted = append(granted, string(p.TenantID))
	}
	for _, t := range v.Tenants(p.Groups) {
		granted = append(granted, string(t))
	}
	if slices.Contains(granted, t.DefaultTenant) {
		return granted, t.DefaultTenant, nil
	}
	return granted, "", nil
}

func (v *Verifier) Identify(r *http.Request) (rag.Principal, error) {
	scheme, raw, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || raw == "" {
		return rag.Principal{}, unauthenticated("missing token")
	}
	jws, err := jose.ParseSigned(raw, joseAlgs)
	if err != nil {
		var alg *jose.ErrUnexpectedSignatureAlgorithm
		if errors.As(err, &alg) {
			return rag.Principal{}, unauthenticated("unsupported algorithm")
		}
		return rag.Principal{}, unauthenticated("malformed token")
	}
	// The claims are read once from this parse; they are trusted only after
	// Verify succeeds, which checks the signature over these same bytes.
	var claims map[string]any
	if err := json.Unmarshal(jws.UnsafePayloadWithoutVerification(), &claims); err != nil || claims == nil {
		return rag.Principal{}, unauthenticated("malformed token")
	}
	tok, err := v.v.Verify(r.Context(), raw)
	if err != nil {
		return rag.Principal{}, unauthenticated(v.reason(claims, err))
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
	// Keycloak types an access token "Bearer"; ID, Refresh, Logout and Offline tokens are other things.
	if claims["typ"] != "Bearer" {
		return rag.Principal{}, unauthenticated("not an access token")
	}
	return v.MapClaims(claims, tok.Subject)
}

// MapClaims maps verified token claims to a principal (tenant and groups) per
// auth.claims and tenancy, before access.admins resolve. The caller has
// verified the token that carries claims; this is the one mapping the bearer
// authenticator and the web login share. With tenancy.tenants the tenant is
// left empty: Select sets it per request.
func (v *Verifier) MapClaims(claims map[string]any, subject string) (rag.Principal, error) {
	ten := v.tenancy.Load()
	if len(ten.Tenants) > 0 {
		return rag.Principal{Subject: subject, Groups: v.groups(claims)}, nil
	}
	tenant := ten.DefaultTenant
	if v.claims.Tenant != "" {
		c := lookup(claims, v.claims.Tenant)
		s, _ := c.(string)
		switch {
		case rag.TenantID(s).Valid():
			tenant = s
		case c != nil || ten.RequireClaim:
			// A malformed claim never falls back to the shared default tenant.
			return rag.Principal{}, fmt.Errorf("%w: tenant claim %q is missing or not %s", rag.ErrForbidden, v.claims.Tenant, rag.TenantPattern)
		}
	}
	// AllGroups stays false: only the local loader grants the wildcard.
	return rag.Principal{Subject: subject, TenantID: rag.TenantID(tenant), Groups: v.groups(claims)}, nil
}

// Tenants lists, in config order, the tenants of tenancy.tenants that groups
// (mapped, as in a principal) grant; nil without tenancy.tenants.
func (v *Verifier) Tenants(groups []string) []rag.TenantID {
	var out []rag.TenantID
	for _, t := range v.tenancy.Load().Tenants {
		if slices.ContainsFunc(t.Groups, func(g string) bool { return slices.Contains(groups, g) }) {
			out = append(out, rag.TenantID(t.Name))
		}
	}
	return out
}

// Select sets the tenant of a principal from MapClaims for one request: the
// granted tenant selected names (the rag.TenantHeader value), else the one
// tenant its groups grant, else, among several granted, tenancy.default_tenant
// when it is one of them. No grant, several granted with no selection and the
// default not among them, or a selection that is not granted is
// rag.ErrForbidden.
// Without tenancy.tenants p is returned as is and selected ignored.
func (v *Verifier) Select(p rag.Principal, selected string) (rag.Principal, error) {
	if len(v.tenancy.Load().Tenants) == 0 {
		if p.TenantID == "" {
			return rag.Principal{}, fmt.Errorf("%w: no tenant", rag.ErrForbidden)
		}
		return p, nil
	}
	granted := v.Tenants(p.Groups)
	switch {
	case selected != "" && slices.Contains(granted, rag.TenantID(selected)):
		p.TenantID = rag.TenantID(selected)
	case selected != "":
		return rag.Principal{}, fmt.Errorf("%w: selected tenant is not granted", rag.ErrForbidden)
	case len(granted) == 1:
		p.TenantID = granted[0]
	case len(granted) == 0:
		return rag.Principal{}, fmt.Errorf("%w: no tenant granted", rag.ErrForbidden)
	case slices.Contains(granted, rag.TenantID(v.tenancy.Load().DefaultTenant)):
		p.TenantID = rag.TenantID(v.tenancy.Load().DefaultTenant)
	default:
		return rag.Principal{}, fmt.Errorf("%w: several tenants granted, select one with %s", rag.ErrForbidden, rag.TenantHeader)
	}
	return p, nil
}

// reason names why Verify rejected a token with these (unverified) claims.
// go-oidc has no typed errors for issuer, audience or signature failures (it
// wraps them with %v; its one typed error, TokenExpiredError, cannot occur
// with SkipExpiryCheck), so issuer and audience are compared here, and only
// the signature falls back to go-oidc's message prefix. Tests pin every
// category on a real token, so a go-oidc wording change fails them.
func (v *Verifier) reason(claims map[string]any, err error) string {
	switch {
	case claims["iss"] != v.issuer:
		return "bad issuer"
	case !hasAudience(claims["aud"], v.audience):
		return "bad audience"
	case strings.HasPrefix(err.Error(), "failed to verify signature"):
		return "bad signature"
	default:
		return "invalid token"
	}
}

// hasAudience reports whether the aud claim (a string or a list) names want.
func hasAudience(aud any, want string) bool {
	if s, ok := aud.(string); ok {
		return s == want
	}
	list, _ := aud.([]any)
	return slices.Contains(list, any(want))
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

// errKeysFloored is the answer to a key set request within KeyRefetchFloor of
// a failed fetch, when no earlier fetch succeeded.
var errKeysFloored = errors.New("key set fetch failed less than KeyRefetchFloor ago")

// keysFloor answers requests for the key set url from memory while the last
// fetch, successful or not, is younger than KeyRefetchFloor: the last good key
// set if there is one, else errKeysFloored. Other requests pass.
type keysFloor struct {
	next http.RoundTripper
	now  func() time.Time
	url  string

	mu   sync.Mutex
	at   time.Time // last fetch attempt; zero before the first
	resp []byte    // last good key set
	hdr  http.Header
}

func (f *keysFloor) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.url == "" || r.URL.String() != f.url {
		return f.next.RoundTrip(r)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.at.IsZero() || f.now().Sub(f.at) >= KeyRefetchFloor {
		f.at = f.now()
		resp, err := f.next.RoundTrip(r)
		if err != nil || resp.StatusCode != http.StatusOK {
			return resp, err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		f.resp, f.hdr = body, resp.Header
	}
	if f.resp == nil {
		return nil, errKeysFloored
	}
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: f.hdr.Clone(),
		Body: io.NopCloser(bytes.NewReader(f.resp)), ContentLength: int64(len(f.resp)), Request: r}, nil
}
