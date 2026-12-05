// Package logintest runs an in-test identity provider with discovery, an
// auto-approving authorization endpoint (PKCE S256 only), the device
// authorization grant and a token endpoint for code, device and refresh
// grants. Tests only.
package logintest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
)

// ClientID is the one public client the provider knows.
const ClientID = "any-rag-cli"

// IdP serves discovery, the authorization endpoint (auto-approve), the
// device endpoints and the token endpoint for code, device and refresh grants.
type IdP struct {
	URL string

	mu        sync.Mutex
	codes     map[string]string // code -> PKCE challenge
	refreshes map[string]bool   // valid refresh tokens
	n         int
	Rotate    bool // refresh issues a new refresh token
	// Observed and tunable by tests.
	badChallenge bool
	SkipState    bool // the authorize endpoint returns a wrong state
	deviceCalls  int
	Pending      int // device polls answered authorization_pending before approving
}

// New starts a provider that serves until the test ends.
func New(t testing.TB) *IdP {
	t.Helper()
	f := &IdP{codes: map[string]string{}, refreshes: map[string]bool{}}
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	f.URL = ts.URL
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer": ts.URL, "authorization_endpoint": ts.URL + "/auth", "token_endpoint": ts.URL + "/token",
			"device_authorization_endpoint": ts.URL + "/device",
		})
	})
	mux.HandleFunc("/auth", f.authorize)
	mux.HandleFunc("/device", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code": "dev-1", "user_code": "ABCD-EFGH", "verification_uri": "https://idp.example.com/device", "expires_in": 60, "interval": 1,
		})
	})
	mux.HandleFunc("/token", f.token)
	return f
}

func (f *IdP) next(prefix string) string {
	f.n++
	return prefix + string(rune('a'+f.n))
}

func (f *IdP) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("client_id") != ClientID {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	code := f.next("code-")
	f.codes[code] = q.Get("code_challenge")
	skip := f.SkipState
	f.mu.Unlock()
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		http.Error(w, "bad redirect", http.StatusBadRequest)
		return
	}
	v := back.Query()
	v.Set("code", code)
	v.Set("state", q.Get("state"))
	if skip {
		v.Set("state", "forged")
	}
	back.RawQuery = v.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (f *IdP) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	fail := func(code string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
	}
	ok := func(refresh string) {
		w.Header().Set("Content-Type", "application/json")
		f.refreshes[refresh] = true
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": f.next("access-"), "refresh_token": refresh, "token_type": "Bearer", "expires_in": 3600,
		})
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		challenge, found := f.codes[r.PostForm.Get("code")]
		delete(f.codes, r.PostForm.Get("code"))
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !found || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
			f.badChallenge = true
			fail("invalid_grant")
			return
		}
		ok(f.next("refresh-"))
	case "urn:ietf:params:oauth:grant-type:device_code":
		f.deviceCalls++
		if r.PostForm.Get("device_code") != "dev-1" {
			fail("invalid_grant")
			return
		}
		if f.Pending > 0 {
			f.Pending--
			fail("authorization_pending")
			return
		}
		ok(f.next("refresh-"))
	case "refresh_token":
		old := r.PostForm.Get("refresh_token")
		if !f.refreshes[old] {
			fail("invalid_grant")
			return
		}
		if f.Rotate {
			delete(f.refreshes, old)
			ok(f.next("refresh-"))
			return
		}
		ok(old)
	default:
		fail("unsupported_grant_type")
	}
}

// revoke makes every refresh token invalid.
func (f *IdP) Revoke() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshes = map[string]bool{}
}

// Tune changes the provider's behaviour under its lock: Rotate (refresh
// issues a new refresh token), SkipState (the authorize endpoint returns a
// forged state), Pending (device polls answered authorization_pending first).
func (f *IdP) Tune(fn func(f *IdP)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// Seen reports whether a code was redeemed with a verifier that did not match
// its challenge, and how many device token requests were made.
func (f *IdP) Seen() (badChallenge bool, deviceCalls int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.badChallenge, f.deviceCalls
}
