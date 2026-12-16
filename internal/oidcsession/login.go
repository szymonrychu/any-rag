package oidcsession

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// pending is the state of one login in progress, sealed in a cookie named after
// its state so that several tabs can sign in at once.
type pending struct {
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Next     string `json:"x"`
	Expiry   int64  `json:"e"`
}

func (m *Manager) pendingCookie(state string) string { return m.c.Name + "_login_" + state }

// Start sends the browser to the issuer to sign in, and back to the callback
// and then to next, a path the app has checked.
func (m *Manager) Start(w http.ResponseWriter, r *http.Request, next string) {
	state, now := rand.Text(), m.now()
	p := pending{Nonce: rand.Text(), Verifier: oauth2.GenerateVerifier(), Next: next, Expiry: now.Add(pendingTTL).Unix()}
	v, err := m.seal("login:"+state, p)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	m.setCookie(w, m.pendingCookie(state), v, m.callbackP, int(pendingTTL.Seconds()))
	http.Redirect(w, r, m.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(p.Verifier), oidc.Nonce(p.Nonce)), http.StatusSeeOther)
}

// Login is a finished sign-in. Previous is the identity of the session this
// browser had before (zero Subject when none), so that the app can keep what
// belongs to the same person and drop the rest.
type Login struct {
	Next     string
	Session  Session
	Previous Session
}

// Callback completes the sign-in: it verifies the answer, stores a new session
// under a new handle (never one the browser sent), deletes the browser's
// previous session and sets the cookie. The app redirects to Login.Next. Errors
// name a category only: they never carry codes, tokens or claim values.
func (m *Manager) Callback(w http.ResponseWriter, r *http.Request) (Login, error) {
	q := r.URL.Query()
	state := q.Get("state")
	var p pending
	c, err := r.Cookie(m.pendingCookie(state))
	if state == "" || err != nil || m.open("login:"+state, c.Value, &p) != nil || !m.now().Before(time.Unix(p.Expiry, 0)) {
		return Login{}, errors.New("no login in progress")
	}
	m.setCookie(w, m.pendingCookie(state), "", m.callbackP, -1) // one attempt per login
	if q.Get("error") != "" {
		return Login{}, errors.New("issuer refused the login")
	}
	// The state is checked by the cookie named after it and the seal bound to it.
	if q.Get("code") == "" {
		return Login{}, errors.New("no code")
	}
	ctx := context.WithValue(r.Context(), oauth2.HTTPClient, m.http)
	tok, err := m.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(p.Verifier))
	if err != nil {
		return Login{}, errors.New("code exchange failed")
	}
	raw, _ := tok.Extra("id_token").(string)
	id, err := m.verifier.Verify(ctx, raw)
	if err != nil || id.Nonce != p.Nonce || id.Subject == "" {
		return Login{}, errors.New("id token rejected")
	}
	var claims map[string]any
	if err := id.Claims(&claims); err != nil {
		return Login{}, errors.New("id token claims unreadable")
	}
	identity, err := m.c.Map(claims, id.Subject)
	if err != nil {
		return Login{}, errors.New("identity refused")
	}
	now := m.now()
	pl := payload{Subject: id.Subject, Identity: identity, Refresh: tok.RefreshToken, IDToken: raw}
	refreshAt, expiresAt, endsAt := m.times(tok, id, now, tok.RefreshToken != "")
	cookie, err := randomHandle()
	if err != nil {
		return Login{}, err
	}
	rec := Record{ID: handleID(cookie), Version: 1, RefreshAt: refreshAt, ExpiresAt: expiresAt, EndsAt: endsAt}
	if rec.Data, err = m.seal(aad(rec.ID), pl); err != nil {
		return Login{}, err
	}
	if err := m.c.Store.Create(ctx, rec); err != nil {
		return Login{}, err
	}
	login := Login{Next: p.Next, Session: pl.session(expiresAt)}
	if old := m.handle(r); old != "" {
		if rec, ok, err := m.c.Store.Get(ctx, old); err == nil && ok {
			if op, err := m.openRecord(rec); err == nil { // an ended session still names its person
				login.Previous = op.session(rec.ExpiresAt)
			}
		}
		if err := m.c.Store.Delete(ctx, old); err != nil {
			m.c.Log.Warn("previous session not deleted", "reason", err.Error())
		}
	}
	if err := m.c.Store.Purge(ctx, now.Add(-keepEnded)); err != nil {
		m.c.Log.Warn("old sessions not purged", "reason", err.Error())
	}
	// The age is the browser maximum, not a session lifetime: the issuer decides that.
	m.setCookie(w, m.sessionCookie(), cookie, "/", cookieMaxAge)
	m.forget(r)
	return login, nil
}

func randomHandle() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
