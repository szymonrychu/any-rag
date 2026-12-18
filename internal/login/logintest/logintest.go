// Package logintest is a fake OAuth issuer for tests of the token source: short
// access tokens on a fake clock, rotating refresh tokens (reusing an old one
// ends the session, as Keycloak does) and switches for "down" and "ended".
package logintest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/login"
)

// Clock is a clock that starts at the real time and only moves when advanced.
type Clock struct {
	mu  sync.Mutex
	off time.Duration
}

// Now is the fake time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.off)
}

// Advance moves the fake time forward.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.off += d
}

// Issuer is a running fake issuer.
type Issuer struct {
	URL      string
	Clock    *Clock
	Lifetime time.Duration // lifetime of an access token; default 60s

	mu        sync.Mutex
	seq       int
	access    map[string]time.Time // access token -> expiry
	owner     map[string]int       // refresh token -> session
	current   map[int]string       // session -> its only valid refresh token
	dead      map[int]bool
	down      bool
	ended     bool
	refreshes int
	revoked   []string
	revokeReq []map[string]string
}

// New starts an issuer that serves until the test ends.
func New(t testing.TB, clock *Clock) *Issuer {
	t.Helper()
	i := &Issuer{Clock: clock, Lifetime: 60 * time.Second, access: map[string]time.Time{},
		owner: map[string]int{}, current: map[int]string{}, dead: map[int]bool{}}
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	i.URL = ts.URL
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": ts.URL, "token_endpoint": ts.URL + "/token", "revocation_endpoint": ts.URL + "/revoke"})
	})
	mux.HandleFunc("/token", i.token)
	mux.HandleFunc("/revoke", i.revoke)
	return i
}

// Params are what login.Params needs to talk to this issuer.
func (i *Issuer) Params() login.Params { return login.Params{Issuer: i.URL, ClientID: "test-client"} }

// SetDown makes the token and revocation endpoints answer 503.
func (i *Issuer) SetDown(v bool) { i.mu.Lock(); i.down = v; i.mu.Unlock() }

// SetEnded makes every refresh answer invalid_grant, as when the SSO session ended.
func (i *Issuer) SetEnded(v bool) { i.mu.Lock(); i.ended = v; i.mu.Unlock() }

// Refreshes counts the refresh grants that succeeded.
func (i *Issuer) Refreshes() int { i.mu.Lock(); defer i.mu.Unlock(); return i.refreshes }

// Live counts the sessions whose refresh token still works.
func (i *Issuer) Live() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	n := 0
	for s := range i.current {
		if !i.dead[s] {
			n++
		}
	}
	return n
}

// Revoked lists the revoked refresh tokens.
func (i *Issuer) Revoked() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]string(nil), i.revoked...)
}

// RevokeRequest is the form of the n-th revocation request.
func (i *Issuer) RevokeRequest(n int) map[string]string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.revokeReq[n]
}

// Valid reports whether token is an access token of this issuer that has not expired.
func (i *Issuer) Valid(token string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	exp, ok := i.access[token]
	return ok && i.Clock.Now().Before(exp)
}

// Login starts a session and returns what 'login' would cache.
func (i *Issuer) Login() login.Entry {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.seq++
	return i.mint(i.seq)
}

func (i *Issuer) mint(session int) login.Entry {
	i.seq++
	at, rt := fmt.Sprintf("at-%d", i.seq), fmt.Sprintf("rt-%d", i.seq)
	exp := i.Clock.Now().Add(i.Lifetime)
	i.access[at] = exp
	i.owner[rt], i.current[session] = session, rt
	return login.Entry{AccessToken: at, RefreshToken: rt, Expiry: exp, Issuer: i.URL}
}

func (i *Issuer) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	rt := r.PostForm.Get("refresh_token")
	s, known := i.owner[rt]
	if r.PostForm.Get("grant_type") != "refresh_token" || i.ended || !known || i.dead[s] || i.current[s] != rt {
		if known {
			i.dead[s] = true // an old refresh token was used: Keycloak ends the whole session
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		return
	}
	i.refreshes++
	e := i.mint(s)
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": e.AccessToken, "refresh_token": e.RefreshToken,
		"token_type": "Bearer", "expires_in": int(i.Lifetime / time.Second)})
}

func (i *Issuer) revoke(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	form := map[string]string{}
	for k := range r.PostForm {
		form[k] = r.PostForm.Get(k)
	}
	i.revokeReq = append(i.revokeReq, form)
	i.revoked = append(i.revoked, r.PostForm.Get("token"))
	if s, ok := i.owner[r.PostForm.Get("token")]; ok {
		i.dead[s] = true
	}
}
