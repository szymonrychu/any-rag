// Package auth is the OIDC resource server: it verifies bearer tokens against
// the configured issuer and maps their claims to a rag.Principal.
package auth

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// ClockSkew is how long after exp a token is still accepted (nbf gets the
// go-oidc leeway of five minutes on top).
const ClockSkew = 30 * time.Second

// SigningAlgs is the algorithm allowlist: asymmetric only, so "none" and
// HS* (an HMAC keyed with the public key) never verify.
var SigningAlgs = []string{
	oidc.RS256, oidc.RS384, oidc.RS512,
	oidc.ES256, oidc.ES384, oidc.ES512,
	oidc.PS256, oidc.PS384, oidc.PS512, oidc.EdDSA,
}

// Verifier authenticates requests by their bearer token.
type Verifier struct {
	v       *oidc.IDTokenVerifier
	claims  config.Claims
	tenancy config.Tenancy
	resolve func(rag.Principal) rag.Principal
}

// New discovers the issuer of a (its discovery document must name the same
// issuer) and builds a verifier that requires a.OIDC.Audience in aud.
// resolve sets the Admin flag from access.admins. ctx bounds discovery and
// later key fetches.
func New(ctx context.Context, a config.Auth, t config.Tenancy, resolve func(rag.Principal) rag.Principal) (*Verifier, error) {
	p, err := oidc.NewProvider(ctx, a.OIDC.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	v := p.VerifierContext(ctx, &oidc.Config{
		ClientID:             a.OIDC.Audience,
		SupportedSigningAlgs: SigningAlgs,
		Now:                  func() time.Time { return time.Now().Add(-ClockSkew) },
	})
	return &Verifier{v: v, claims: a.Claims, tenancy: t, resolve: resolve}, nil
}

// Authenticate is an api.Authenticator: a missing or invalid token is
// rag.ErrUnauthenticated, a token without a required tenant claim
// rag.ErrForbidden.
func (v *Verifier) Authenticate(r *http.Request) (rag.Principal, error) {
	scheme, raw, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || raw == "" {
		return rag.Principal{}, fmt.Errorf("%w: no bearer token", rag.ErrUnauthenticated)
	}
	tok, err := v.v.Verify(r.Context(), raw)
	if err != nil {
		return rag.Principal{}, fmt.Errorf("%w: %w", rag.ErrUnauthenticated, err)
	}
	var claims map[string]any
	if err := tok.Claims(&claims); err != nil {
		return rag.Principal{}, fmt.Errorf("%w: %w", rag.ErrUnauthenticated, err)
	}
	if tok.Subject == "" {
		return rag.Principal{}, fmt.Errorf("%w: token has no sub", rag.ErrUnauthenticated)
	}
	tenant := v.tenancy.DefaultTenant
	if v.claims.Tenant != "" {
		c := lookup(claims, v.claims.Tenant)
		s, _ := c.(string)
		switch {
		case s != "":
			tenant = s
		case c != nil || v.tenancy.RequireClaim:
			// A malformed claim never falls back to the shared default tenant.
			return rag.Principal{}, fmt.Errorf("%w: token lacks a string tenant claim %q", rag.ErrForbidden, v.claims.Tenant)
		}
	}
	// AllGroups stays false: only the local loader grants the wildcard.
	return v.resolve(rag.Principal{Subject: tok.Subject, TenantID: rag.TenantID(tenant), Groups: v.groups(claims)}), nil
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
