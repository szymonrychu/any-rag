// Package authtest runs an in-test OIDC issuer (discovery and JWKS) with a key
// generated per test, and mints tokens signed by it. Tests only.
package authtest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/coreos/go-oidc/v3/oidc/oidctest"
)

// Audience is the audience Token sets unless the claims override it.
const Audience = "any-rag"

// Issuer is a running test issuer.
type Issuer struct {
	URL string

	mu  sync.Mutex
	srv *oidctest.Server
	key *rsa.PrivateKey
	kid string
	n   int

	login  map[string]any // extra claims of the ID tokens the token endpoint issues
	grants map[string]grant
}

// grant is an authorization code the authorize endpoint issued.
type grant struct{ challenge, nonce, clientID, redirect string }

// New starts an issuer that serves until the test ends.
func New(t testing.TB) *Issuer {
	t.Helper()
	i := &Issuer{srv: &oidctest.Server{}, grants: map[string]grant{}}
	i.Rotate(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth":
			i.authorize(w, r)
			return
		case "/token":
			i.token(t, w, r)
			return
		}
		i.mu.Lock()
		defer i.mu.Unlock()
		i.srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	i.srv.SetIssuer(ts.URL)
	i.URL = ts.URL
	return i
}

// Rotate replaces the signing key with a new one under a new kid; the key set
// serves only the new key from then on.
func (i *Issuer) Rotate(t testing.TB) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.n++
	i.key, i.kid = key, fmt.Sprintf("k%d", i.n)
	i.srv.PublicKeys = []oidctest.PublicKey{{PublicKey: key.Public(), KeyID: i.kid, Algorithm: oidc.RS256}}
}

// Token signs RS256 claims: iss, aud (Audience), sub ("alice") and exp (one
// hour ahead) default, and claims overrides or adds; a nil value removes the
// claim.
func (i *Issuer) Token(t testing.TB, claims map[string]any) string {
	t.Helper()
	c := map[string]any{"iss": i.URL, "aud": Audience, "sub": "alice", "exp": time.Now().Add(time.Hour).Unix()}
	for k, v := range claims {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return i.Sign(string(b))
}

// Sign signs payload as is (RS256, current key), for malformed claims.
func (i *Issuer) Sign(payload string) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return oidctest.SignIDToken(i.key, i.kid, oidc.RS256, payload)
}

// SetLogin sets extra claims (sub, groups, ...) for the ID tokens the token
// endpoint issues from then on.
func (i *Issuer) SetLogin(claims map[string]any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.login = claims
}

// authorize is the authorization endpoint: it approves at once and redirects
// back with a one-time code (PKCE S256 only).
func (i *Issuer) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	code := rand.Text()
	i.mu.Lock()
	i.grants[code] = grant{q.Get("code_challenge"), q.Get("nonce"), q.Get("client_id"), q.Get("redirect_uri")}
	i.mu.Unlock()
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	v := back.Query()
	v.Set("code", code)
	v.Set("state", q.Get("state"))
	back.RawQuery = v.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

// token is the token endpoint: it redeems a code once, checking the PKCE
// verifier, and returns an ID token whose aud is the client.
func (i *Issuer) token(t testing.TB, w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "authorization_code" {
		http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
		return
	}
	i.mu.Lock()
	g, ok := i.grants[r.PostForm.Get("code")]
	delete(i.grants, r.PostForm.Get("code"))
	login := i.login
	i.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge || r.PostForm.Get("redirect_uri") != g.redirect {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	claims := map[string]any{"aud": g.clientID, "nonce": g.nonce}
	for k, v := range login {
		claims[k] = v
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "opaque", "token_type": "Bearer", "id_token": i.Token(t, claims)})
}
