package web

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/rag"
)

const (
	sessionCookie = "anyrag_session"
	loginCookie   = "anyrag_login"
	tenantCookie  = "anyrag_tenant"
	loginTTL      = 10 * time.Minute
	httpTimeout   = 10 * time.Second
	loginPath     = "/auth/login"
	callbackPath  = "/auth/callback"
	logoutPath    = "/auth/logout"
	tenantPath    = "/auth/tenant"
	defaultNext   = "/collections"
)

// OIDCConfig configures browser login (authorization code with PKCE; a public
// client, no client secret).
type OIDCConfig struct {
	Issuer      string
	ClientID    string
	RedirectURL string // the public URL of /auth/callback
	// SessionKey keys the cookie encryption; it is never logged or echoed.
	SessionKey  string
	SigningAlgs []string
	// Map turns the claims of the verified ID token into a principal (tenant,
	// groups); Select then sets the request's tenant from the session and the
	// rag.TenantHeader value (required with Map) and Resolve
	// applies the admin rules, both on every request.
	Map     func(claims map[string]any, subject string) (rag.Principal, error)
	Select  func(p rag.Principal, selected string) (rag.Principal, error)
	Resolve func(rag.Principal) rag.Principal
	// Tenants lists the tenants a user's groups grant (nil without
	// tenancy.tenants); with several the UI shows a picker.
	Tenants func(groups []string) []rag.TenantID
	// SessionTTL is how long a session (and the tenant choice) lasts from
	// sign-in, whatever the ID token's own expiry is; defaultSessionTTL
	// when zero or less. The ID token is verified, expiry included, at the callback only.
	SessionTTL time.Duration
	Now        func() time.Time // time.Now when nil
}

// OIDC is the browser login: the /auth routes and the session authenticator.
// The session is an AES-GCM sealed cookie: no server state, no refresh token
// and no sliding renewal. It ends SessionTTL after sign-in, whatever the ID
// token's expiry; a group removed at the identity provider therefore keeps
// working here until then.
type OIDC struct {
	c        OIDCConfig
	oauth    *oauth2.Config
	verifier *oidc.IDTokenVerifier
	aead     cipher.AEAD
	client   *http.Client
	secure   bool
}

// NewOIDC runs discovery against the issuer.
func NewOIDC(ctx context.Context, c OIDCConfig) (*OIDC, error) {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.SessionTTL <= 0 {
		c.SessionTTL = defaultSessionTTL
	}
	if c.Resolve == nil {
		c.Resolve = func(p rag.Principal) rag.Principal { return p }
	}
	if c.Map != nil && c.Select == nil {
		return nil, errors.New("oidc: Select is required with Map (a session must never carry an unselected tenant)")
	}
	client := &http.Client{Timeout: httpTimeout}
	p, err := oidc.NewProvider(oidc.ClientContext(ctx, client), c.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	ep := p.Endpoint()
	ep.AuthStyle = oauth2.AuthStyleInParams
	key, err := hkdf.Key(sha256.New, []byte(c.SessionKey), nil, "any-rag ui session cookie v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &OIDC{
		c:        c,
		oauth:    &oauth2.Config{ClientID: c.ClientID, Endpoint: ep, RedirectURL: c.RedirectURL, Scopes: []string{oidc.ScopeOpenID, "profile"}},
		verifier: p.VerifierContext(oidc.ClientContext(ctx, client), &oidc.Config{ClientID: c.ClientID, SupportedSigningAlgs: c.SigningAlgs, Now: c.Now}),
		aead:     aead,
		client:   client,
		secure:   strings.HasPrefix(c.RedirectURL, "https:"),
	}, nil
}

// session is the cookie payload: the mapped principal and when the session ends.
type session struct {
	Subject string   `json:"s"`
	Tenant  string   `json:"t"`
	Groups  []string `json:"g"`
	Expiry  int64    `json:"e"`
}

func (s session) principal() rag.Principal {
	return rag.Principal{Subject: s.Subject, TenantID: rag.TenantID(s.Tenant), Groups: s.Groups}
}

// origin reads who and where a form was sent from out of a session that has
// ended (the browser still sends its cookies for resendTTL after the sealed
// expiry). It authenticates nothing: it only names the login and the tenant
// that a resend must still match. ok is false when the cookies are gone, forged,
// of another key or older than resendTTL past the end, and when several
// tenants are granted but none resolves: a token for no tenant could never
// match a later sign-in. Without tenancy.tenants the tenant is legitimately
// empty.
func (o *OIDC) origin(r *http.Request) (subject, tenant string, ok bool) {
	var s session
	if o.open("session", r, sessionCookie, &s) != nil || s.Subject == "" || !o.c.Now().Before(time.Unix(s.Expiry, 0).Add(resendTTL)) {
		return "", "", false
	}
	var c tenantChoice
	selected := ""
	if o.open("tenant", r, tenantCookie, &c) == nil && c.Subject == s.Subject {
		selected = c.Tenant
	}
	if p, err := o.c.Select(s.principal(), selected); err == nil {
		tenant = string(p.TenantID)
	}
	if tenant == "" && o.c.Tenants != nil && len(o.c.Tenants(s.Groups)) > 1 {
		return "", "", false
	}
	return s.Subject, tenant, true
}

// tenantChoice is the picker cookie payload: the tenant a user chose, bound to
// the subject and ending with the session.
type tenantChoice struct {
	Subject string `json:"s"`
	Tenant  string `json:"t"`
	Expiry  int64  `json:"e"`
}

// pending is the state of a login in progress.
type pending struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Next     string `json:"x"`
	Expiry   int64  `json:"e"`
}

// seal encrypts v for one cookie purpose: the purpose is authenticated data, so
// a login cookie is never accepted as a session.
func (o *OIDC) seal(purpose string, v any) (string, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, o.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(o.aead.Seal(nonce, nonce, plain, []byte(purpose))), nil
}

func (o *OIDC) open(purpose string, r *http.Request, name string, v any) error {
	c, err := r.Cookie(name)
	if err != nil {
		return err
	}
	return o.openValue(purpose, c.Value, v)
}

// openValue reads a value sealed for purpose into v.
func (o *OIDC) openValue(purpose, value string, v any) error {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(raw) < o.aead.NonceSize() {
		return errors.New("malformed cookie")
	}
	n := o.aead.NonceSize()
	plain, err := o.aead.Open(nil, raw[:n], raw[n:], []byte(purpose))
	if err != nil {
		return errors.New("cookie rejected")
	}
	return json.Unmarshal(plain, v)
}

// resendTTL is how long the browser keeps the session and tenant cookies past
// their sealed expiry, and how long a resend field stays valid. The sealed
// expiry alone decides whether a session is alive; the extra time only lets the
// "sign-in ended" page name who and where a form was sent from.
const resendTTL = 24 * time.Hour

func (o *OIDC) setCookie(w http.ResponseWriter, name, value string, expires time.Time) {
	c := &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: o.secure,
		// Lax: the callback is a cross-site top-level navigation from the issuer.
		SameSite: http.SameSiteLaxMode}
	if value == "" {
		c.MaxAge = -1
	} else {
		c.Expires = expires
	}
	http.SetCookie(w, c)
}

// Authenticate is the UI's api.Authenticator: the principal of the session
// cookie, rag.ErrUnauthenticated when it is missing, forged or expired, and
// the rag.ErrForbidden of Select when no tenant can be set.
func (o *OIDC) Authenticate(r *http.Request) (rag.Principal, error) {
	s, err := o.session(r)
	if err != nil {
		return rag.Principal{}, err
	}
	selected := r.Header.Get(rag.TenantHeader)
	if selected == "" {
		selected = o.chosen(r, s)
	}
	p, err := o.c.Select(s.principal(), selected)
	if err != nil {
		if selected == "" && o.c.Tenants != nil && len(o.c.Tenants(s.Groups)) > 1 {
			return rag.Principal{}, errChooseTenant
		}
		return rag.Principal{}, err
	}
	if p.TenantID == "" {
		return rag.Principal{}, fmt.Errorf("%w: no tenant", rag.ErrForbidden)
	}
	return o.c.Resolve(p), nil
}

// errChooseTenant is a login in several tenants that has chosen none (and has
// no default among them): a GET shows the choice, anything else is refused as
// forbidden.
var errChooseTenant = fmt.Errorf("%w: choose a tenant first: open a page and pick one", rag.ErrForbidden)

// session reads the live session of a request: rag.Unauthenticated when it
// is missing, forged or expired.
func (o *OIDC) session(r *http.Request) (session, error) {
	var s session
	if err := o.open("session", r, sessionCookie, &s); err != nil {
		return session{}, rag.Unauthenticated{Reason: "no session"}
	}
	if s.Subject == "" || !o.c.Now().Before(time.Unix(s.Expiry, 0)) {
		return session{}, rag.Unauthenticated{Reason: "session expired"}
	}
	return s, nil
}

// chosen is the tenant the picker stored for this session ("" when none). It
// is not checked here: Select rejects a choice the user is no longer granted.
func (o *OIDC) chosen(r *http.Request, s session) string {
	var c tenantChoice
	if o.open("tenant", r, tenantCookie, &c) != nil || c.Subject != s.Subject || !o.c.Now().Before(time.Unix(c.Expiry, 0)) {
		return ""
	}
	return c.Tenant
}

// picker returns the tenants to offer and the one in force; nil unless the
// session's groups grant several.
func (o *OIDC) picker(r *http.Request) (granted []rag.TenantID, current string) {
	s, err := o.session(r)
	if err != nil || o.c.Tenants == nil {
		return nil, ""
	}
	if granted = o.c.Tenants(s.Groups); len(granted) < 2 {
		return nil, ""
	}
	current = o.chosen(r, s)
	if !slices.Contains(granted, rag.TenantID(current)) {
		current = ""
	}
	return granted, current
}

// choose stores the picked tenant; a tenant the session's groups do not grant
// is rag.ErrForbidden and nothing is stored.
func (o *OIDC) choose(w http.ResponseWriter, r *http.Request) error {
	s, err := o.session(r)
	if err != nil {
		return err
	}
	t := r.PostFormValue("tenant")
	if o.c.Tenants == nil || !slices.Contains(o.c.Tenants(s.Groups), rag.TenantID(t)) {
		return fmt.Errorf("%w: tenant is not granted", rag.ErrForbidden)
	}
	v, err := o.seal("tenant", tenantChoice{Subject: s.Subject, Tenant: t, Expiry: s.Expiry})
	if err != nil {
		return err
	}
	o.setCookie(w, tenantCookie, v, time.Unix(s.Expiry, 0).Add(resendTTL))
	http.Redirect(w, r, safeNext(r.PostFormValue("next")), http.StatusSeeOther)
	return nil
}

// authenticator is Authenticate, with requests that carry an Authorization
// header (scripts, tests) still going to bearer when it is set.
func (o *OIDC) authenticator(bearer api.Authenticator) api.Authenticator {
	return func(r *http.Request) (rag.Principal, error) {
		if bearer != nil && r.Header.Get("Authorization") != "" {
			return bearer(r)
		}
		return o.Authenticate(r)
	}
}

// loginURL is where an unauthenticated browser starts.
func loginURL(next string) string { return loginPath + "?next=" + url.QueryEscape(next) }

// safeNext keeps the post-login redirect on this site: a path only. Browsers
// strip TAB, CR and LF inside a Location value, so every control byte and the
// backslash are refused outright.
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.ContainsFunc(next, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
		return defaultNext
	}
	if u, err := url.Parse(next); err != nil || u.Scheme != "" || u.Host != "" {
		return defaultNext
	}
	return next
}

var errLogin = errors.New("login failed")

func (o *OIDC) routes(mux *http.ServeMux, h *handler) {
	mux.HandleFunc("GET "+loginPath, o.start)
	mux.HandleFunc("GET "+callbackPath, func(w http.ResponseWriter, r *http.Request) {
		if err := o.callback(w, r); err != nil {
			h.o.Log.Debug("ui login failed", "reason", err.Error())
			h.fail(w, r, errLogin)
		}
	})
	mux.HandleFunc("POST "+tenantPath, func(w http.ResponseWriter, r *http.Request) {
		err := h.checkCSRF(r)
		if err == nil {
			err = o.choose(w, r)
		}
		if err != nil {
			h.fail(w, r, err)
		}
	})
	mux.HandleFunc("POST "+logoutPath, func(w http.ResponseWriter, r *http.Request) {
		if err := h.checkCSRF(r); err != nil {
			h.fail(w, r, err)
			return
		}
		o.setCookie(w, sessionCookie, "", time.Time{})
		o.setCookie(w, tenantCookie, "", time.Time{})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
}

func (o *OIDC) start(w http.ResponseWriter, r *http.Request) {
	rnd := func() string { return rand.Text() }
	p := pending{State: rnd(), Nonce: rnd(), Verifier: oauth2.GenerateVerifier(), Next: safeNext(r.URL.Query().Get("next")), Expiry: o.c.Now().Add(loginTTL).Unix()}
	v, err := o.seal("login", p)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	o.setCookie(w, loginCookie, v, time.Unix(p.Expiry, 0))
	http.Redirect(w, r, o.oauth.AuthCodeURL(p.State, oauth2.S256ChallengeOption(p.Verifier), oidc.Nonce(p.Nonce)), http.StatusSeeOther)
}

// callback completes the login. Errors name a category only: they are logged
// at Debug and never carry codes, tokens or claim values.
func (o *OIDC) callback(w http.ResponseWriter, r *http.Request) error {
	var p pending
	if err := o.open("login", r, loginCookie, &p); err != nil || !o.c.Now().Before(time.Unix(p.Expiry, 0)) {
		return errors.New("no login in progress")
	}
	o.setCookie(w, loginCookie, "", time.Time{}) // one attempt per login
	q := r.URL.Query()
	if q.Get("error") != "" {
		return errors.New("issuer refused the login")
	}
	if q.Get("state") != p.State || q.Get("code") == "" {
		return errors.New("state mismatch")
	}
	ctx := context.WithValue(r.Context(), oauth2.HTTPClient, o.client)
	tok, err := o.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(p.Verifier))
	if err != nil {
		return errors.New("code exchange failed")
	}
	raw, _ := tok.Extra("id_token").(string)
	id, err := o.verifier.Verify(ctx, raw)
	if err != nil || id.Nonce != p.Nonce || id.Subject == "" {
		return errors.New("id token rejected")
	}
	var claims map[string]any
	if err := id.Claims(&claims); err != nil {
		return errors.New("id token claims unreadable")
	}
	pr, err := o.c.Map(claims, id.Subject)
	if err != nil {
		return errors.New("claims not accepted")
	}
	// The ID token is verified above, expiry included; the session then lasts
	// SessionTTL from now, whatever the token's own (often 60 s) expiry is.
	end := o.c.Now().Add(o.c.SessionTTL)
	v, err := o.seal("session", session{Subject: pr.Subject, Tenant: string(pr.TenantID), Groups: pr.Groups, Expiry: end.Unix()})
	if err != nil {
		return err
	}
	o.setCookie(w, sessionCookie, v, end.Add(resendTTL))
	o.setCookie(w, tenantCookie, "", time.Time{}) // a new login starts without a stored choice
	http.Redirect(w, r, p.Next, http.StatusSeeOther)
	return nil
}

// defaultSessionTTL is the session length when OIDCConfig.SessionTTL is unset;
// serve always passes ui.session_ttl, whose default is the same 8h.
const defaultSessionTTL = 8 * time.Hour
