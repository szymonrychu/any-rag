package oidcsession

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// None of these is a session lifetime: the identity provider decides that.
const (
	skew         = 30 * time.Second // clock skew allowed past an identity's expiry
	refreshLead  = 30 * time.Second // refresh this long (at most) before the identity expires
	retryAfter   = 5 * time.Second  // wait after a refresh that could not be made
	stageTimeout = 5 * time.Second  // one stage of a refresh: the token call, the verification, the save
	httpTimeout  = 10 * time.Second
	pendingTTL   = time.Hour       // a login must be finished within this
	keepEnded    = 24 * time.Hour  // an ended session's name is kept, so a form can be sent again
	cookieMaxAge = 400 * 24 * 3600 // the browser's maximum; it says nothing about the session
	pollEvery    = 60 * time.Millisecond
)

// Config configures a Manager.
type Config struct {
	Issuer      string
	ClientID    string // a public client: no secret, PKCE S256
	RedirectURL string // the public URL of the callback
	// Key keys the sealing of rows and of the app's cookies; it is never logged.
	Key string
	// Name is the app's name: the prefix of the cookies and part of the key derivation.
	Name        string
	SigningAlgs []string
	Scopes      []string // openid and profile when empty
	Store       Store
	// Map makes the app's identity from the claims of a verified ID token. An
	// error ends the session (at a refresh) or fails the login.
	Map func(claims map[string]any, subject string) (json.RawMessage, error)
	Log *slog.Logger
	Now func() time.Time // time.Now when nil
}

// Manager is the sessions of one app. Copies of an app run one Manager each,
// all on the same Store.
type Manager struct {
	c         Config
	oauth     *oauth2.Config
	verifier  *oidc.IDTokenVerifier
	aead      cipher.AEAD
	http      *http.Client
	keyFails  *atomic.Int64 // failed fetches of the signing keys
	revoke    string        // revocation_endpoint, "" when the issuer has none
	endSessn  string        // end_session_endpoint, "" when the issuer has none
	stage     time.Duration // the budget of one stage of a refresh
	secure    bool
	callbackP string // the path of RedirectURL, where the login cookies live
}

// New runs discovery against the issuer and derives the sealing key.
func New(ctx context.Context, c Config) (*Manager, error) {
	if c.Store == nil || c.Map == nil || c.Name == "" || c.Key == "" {
		return nil, errors.New("oidcsession: Store, Map, Name and Key are required")
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
	if len(c.Scopes) == 0 {
		c.Scopes = []string{oidc.ScopeOpenID, "profile"}
	}
	redirect, err := url.Parse(c.RedirectURL)
	if err != nil {
		return nil, fmt.Errorf("oidcsession: redirect url: %w", err)
	}
	aead, err := newAEAD(c.Key, c.Name)
	if err != nil {
		return nil, err
	}
	m := &Manager{c: c, aead: aead, http: &http.Client{Timeout: httpTimeout}, keyFails: new(atomic.Int64), stage: stageTimeout,
		secure: redirect.Scheme == "https", callbackP: redirect.Path}
	prov, err := oidc.NewProvider(oidc.ClientContext(ctx, m.http), c.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	var doc struct {
		JWKS       string `json:"jwks_uri"`
		Revocation string `json:"revocation_endpoint"`
		EndSession string `json:"end_session_endpoint"`
	}
	if err := prov.Claims(&doc); err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	m.revoke, m.endSessn = doc.Revocation, doc.EndSession
	// The signing keys are fetched through a client that counts its failures, to
	// tell a verification that could not run from an ID token that is wrong.
	keys := &http.Client{Timeout: httpTimeout, Transport: &countingTransport{next: http.DefaultTransport, fails: m.keyFails}}
	m.verifier = oidc.NewVerifier(c.Issuer, oidc.NewRemoteKeySet(oidc.ClientContext(ctx, keys), doc.JWKS),
		&oidc.Config{ClientID: c.ClientID, SupportedSigningAlgs: c.SigningAlgs, Now: c.Now})
	ep := prov.Endpoint()
	ep.AuthStyle = oauth2.AuthStyleInParams
	m.oauth = &oauth2.Config{ClientID: c.ClientID, Endpoint: ep, RedirectURL: c.RedirectURL, Scopes: c.Scopes}
	return m, nil
}

type countingTransport struct {
	next  http.RoundTripper
	fails *atomic.Int64
}

// keysLimit is the most a key set may weigh.
const keysLimit = 1 << 20

// RoundTrip counts every way a fetch of the signing keys fails: no answer, any
// answer but 200, a body that stalls, breaks off, is too big or is no key set (a
// proxy's page). It reads the body for that and hands the bytes on.
func (t *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(r)
	if err != nil || resp.StatusCode != http.StatusOK { // not a bad token: a keys endpoint that cannot serve
		t.fails.Add(1)
		return resp, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, keysLimit+1))
	_ = resp.Body.Close()
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err == nil && (len(body) > keysLimit || json.Unmarshal(body, &set) != nil || set.Keys == nil) {
		err = errors.New("the answer is not a key set")
	}
	if err != nil {
		t.fails.Add(1)
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

// refreshBudget is the longest a refresh runs after it took the lease: the
// token call, the verification and the save, one stage each.
func (m *Manager) refreshBudget() time.Duration { return 3 * m.stage }

// leaseFor is how long a refresh holds its row: its whole budget and a stage
// more, so a live refresh is never overtaken while a crashed one is taken over soon.
func (m *Manager) leaseFor() time.Duration { return m.refreshBudget() + m.stage }

// waitFor is how long a caller whose identity is out of date waits for another's refresh.
func (m *Manager) waitFor() time.Duration { return 2 * m.stage }

func (m *Manager) now() time.Time { return m.c.Now() }

// payload is what a row seals: the identity always, the tokens while the
// session lives.
type payload struct {
	Subject  string          `json:"s"`
	Identity json.RawMessage `json:"p"`
	Refresh  string          `json:"r,omitempty"`
	IDToken  string          `json:"i,omitempty"` // the id_token_hint of the logout
}

func (p payload) session(expiresAt time.Time) Session {
	return Session{Subject: p.Subject, Identity: p.Identity, ExpiresAt: expiresAt}
}

// aad binds a sealed row to its id, so a row copied under another id is refused.
func aad(id string) string { return "session:" + id }

func (m *Manager) openRecord(r Record) (payload, error) {
	var p payload
	err := m.open(aad(r.ID), r.Data, &p)
	return p, err
}

// handleID is the row id of a cookie value: the table never holds the cookie itself.
func handleID(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func (m *Manager) sessionCookie() string { return m.c.Name + "_session" }

// handle reads the session cookie of a request; "" when there is none.
func (m *Manager) handle(r *http.Request) string {
	c, err := r.Cookie(m.sessionCookie())
	if err != nil || c.Value == "" || len(c.Value) > 128 {
		return ""
	}
	return handleID(c.Value)
}

// setCookie sets a cookie, or with a negative maxAge clears it. It is HttpOnly,
// Secure when the public URL is https and Lax: the callback is a cross-site
// navigation from the issuer, which a Strict cookie would miss, and POSTs are
// covered by the app's CSRF token.
func (m *Manager) setCookie(w http.ResponseWriter, name, value, path string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, MaxAge: maxAge, HttpOnly: true, Secure: m.secure, SameSite: http.SameSiteLaxMode})
}

// SetCookie sets (or, with an empty value, clears) an app cookie the way the
// session cookie is set. Its age is the browser maximum, not a lifetime.
func (m *Manager) SetCookie(w http.ResponseWriter, name, value string) {
	if value == "" {
		m.setCookie(w, name, "", "/", -1)
		return
	}
	m.setCookie(w, name, value, "/", cookieMaxAge)
}

// times works out the three times of a token answer. The lifetime is
// expires_in, else what the ID token's exp says; the refresh comes a lead
// (30 s, at most a quarter of the lifetime) before the end. refresh_expires_in
// (absent or 0 means no known end) says when the issuer's session ends unused.
func (m *Manager) times(tok *oauth2.Token, id *oidc.IDToken, now time.Time, hasRefresh bool) (refreshAt, expiresAt, endsAt time.Time) {
	life := time.Duration(tok.ExpiresIn) * time.Second
	if life <= 0 && id != nil {
		life = id.Expiry.Sub(now)
	}
	life = max(life, 0)
	expiresAt = now.Add(life)
	refreshAt = expiresAt.Add(-min(refreshLead, life/4))
	if secs := extraSeconds(tok.Extra("refresh_expires_in")); secs > 0 {
		endsAt = now.Add(secs)
	}
	if !hasRefresh { // nothing to renew with: the session ends with the identity
		refreshAt, endsAt = expiresAt, expiresAt
	}
	return refreshAt, expiresAt, endsAt
}

// extraSeconds reads a number of seconds that a token answer may carry as a
// JSON number, a json.Number or a string.
func extraSeconds(v any) time.Duration {
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case int64:
		f = float64(x)
	case int:
		f = float64(x)
	case json.Number:
		f, _ = x.Float64()
	case string:
		n := json.Number(strings.TrimSpace(x))
		f, _ = n.Float64()
	}
	return time.Duration(f * float64(time.Second))
}
