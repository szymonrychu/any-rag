// Package authtest runs an in-test OIDC issuer (discovery, JWKS, an
// auto-approving authorization endpoint, the device authorization grant and a
// token endpoint for code, device and refresh grants) with a key generated per
// test, and mints tokens signed by it. Tests only.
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

	login     map[string]any // extra claims of the ID tokens the token endpoint issues
	grants    map[string]grant
	refreshes map[string]bool // valid refresh tokens

	// Behaviour knobs for CLI login tests; set them with Tune.
	RotateRefresh bool // a refresh grant issues a new refresh token
	ForgeState    bool // the authorize endpoint returns a wrong state
	DevicePending int  // device polls answered authorization_pending before approving

	badChallenge bool
	deviceCalls  int
	deviceChall  string // PKCE challenge of the pending device authorization
}

// grant is an authorization code the authorize endpoint issued.
type grant struct{ challenge, nonce, clientID, redirect string }

// New starts an issuer that serves until the test ends.
func New(t testing.TB) *Issuer {
	t.Helper()
	i := &Issuer{srv: &oidctest.Server{}, grants: map[string]grant{}, refreshes: map[string]bool{}}
	i.Rotate(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth":
			i.authorize(w, r)
			return
		case "/token":
			i.token(t, w, r)
			return
		case "/device":
			i.device(w, r)
			return
		case "/.well-known/openid-configuration":
			i.discovery(w, r)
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
	forge := i.ForgeState
	i.mu.Unlock()
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	v := back.Query()
	v.Set("code", code)
	v.Set("state", q.Get("state"))
	if forge {
		v.Set("state", "forged")
	}
	back.RawQuery = v.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

// Tune changes the behaviour knobs (RotateRefresh, ForgeState, DevicePending)
// under the issuer's lock.
func (i *Issuer) Tune(fn func(i *Issuer)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	fn(i)
}

// RevokeRefresh makes every refresh token issued so far invalid.
func (i *Issuer) RevokeRefresh() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.refreshes = map[string]bool{}
}

// Seen reports whether a code was redeemed with a PKCE verifier that did not
// match its challenge (code or device grant), and how many device token requests were made.
func (i *Issuer) Seen() (badChallenge bool, deviceCalls int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.badChallenge, i.deviceCalls
}

// discovery serves the library's discovery document plus the device
// authorization endpoint.
func (i *Issuer) discovery(w http.ResponseWriter, r *http.Request) {
	rec := httptest.NewRecorder()
	i.mu.Lock()
	i.srv.ServeHTTP(rec, r)
	i.mu.Unlock()
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		http.Error(w, "discovery", http.StatusInternalServerError)
		return
	}
	doc["device_authorization_endpoint"] = i.URL + "/device"
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}

// device is the device authorization endpoint (RFC 8628). Like a client that
// requires PKCE, it refuses a request without an S256 challenge.
func (i *Issuer) device(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil || r.PostForm.Get("code_challenge_method") != "S256" || r.PostForm.Get("code_challenge") == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_request","error_description":"Missing parameter: code_challenge_method"}`))
		return
	}
	i.mu.Lock()
	i.deviceChall = r.PostForm.Get("code_challenge")
	i.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"device_code": "dev-1", "user_code": "ABCD-EFGH", "verification_uri": "https://idp.example.com/device", "expires_in": 60, "interval": 1,
	})
}

// deviceVerifierOK reports whether verifier matches the challenge of the
// device authorization; i.mu must be held.
func (i *Issuer) deviceVerifierOK(verifier string) bool {
	sum := sha256.Sum256([]byte(verifier))
	return i.deviceChall != "" && base64.RawURLEncoding.EncodeToString(sum[:]) == i.deviceChall
}

// nextLocked returns a distinct token string; i.mu must be held.
func (i *Issuer) nextLocked(prefix string) string {
	i.n++
	return fmt.Sprintf("%s%d", prefix, i.n)
}

// token is the token endpoint for the code, device and refresh grants. A code
// is redeemed once, checking the PKCE verifier; the code grant also returns an
// ID token whose aud is the client. Every grant returns an access token that
// expires in an hour and a refresh token.
func (i *Issuer) token(t testing.TB, w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
		return
	}
	fail := func(code string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
	}
	i.mu.Lock()
	body := map[string]any{"token_type": "Bearer", "expires_in": 3600}
	var login map[string]any
	var clientID, nonce string
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		g, ok := i.grants[r.PostForm.Get("code")]
		delete(i.grants, r.PostForm.Get("code"))
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge || r.PostForm.Get("redirect_uri") != g.redirect {
			i.badChallenge = true
			i.mu.Unlock()
			fail("invalid_grant")
			return
		}
		login, clientID, nonce = i.login, g.clientID, g.nonce
		body["refresh_token"] = i.nextLocked("refresh-")
	case "urn:ietf:params:oauth:grant-type:device_code":
		i.deviceCalls++
		switch {
		case r.PostForm.Get("device_code") != "dev-1":
			i.mu.Unlock()
			fail("invalid_grant")
			return
		case !i.deviceVerifierOK(r.PostForm.Get("code_verifier")):
			i.badChallenge = true
			i.mu.Unlock()
			fail("invalid_grant")
			return
		case i.DevicePending > 0:
			i.DevicePending--
			i.mu.Unlock()
			fail("authorization_pending")
			return
		}
		body["refresh_token"] = i.nextLocked("refresh-")
	case "refresh_token":
		old := r.PostForm.Get("refresh_token")
		if !i.refreshes[old] {
			i.mu.Unlock()
			fail("invalid_grant")
			return
		}
		body["refresh_token"] = old
		if i.RotateRefresh {
			delete(i.refreshes, old)
			body["refresh_token"] = i.nextLocked("refresh-")
		}
	default:
		i.mu.Unlock()
		fail("unsupported_grant_type")
		return
	}
	i.refreshes[body["refresh_token"].(string)] = true
	body["access_token"] = i.nextLocked("access-")
	i.mu.Unlock()
	if clientID != "" {
		claims := map[string]any{"aud": clientID, "nonce": nonce}
		for k, v := range login {
			claims[k] = v
		}
		body["id_token"] = i.Token(t, claims)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}
