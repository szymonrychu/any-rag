// Package authtest runs an in-test OIDC issuer (discovery, JWKS, an
// auto-approving authorization endpoint, the device authorization grant, a
// token endpoint for code, device and refresh grants, a revocation and an end
// session endpoint) with a key generated per test, and mints tokens signed by
// it. Its login sessions can be given token lifetimes, a refresh token that
// rotates as Keycloak's does, an end and an outage, all on a clock the test
// moves. Tests only.
package authtest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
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

	login         map[string]any // extra claims of the ID tokens the code grant issues
	grants        map[string]grant
	sessions      map[string]*session // login sessions by id
	tokens        map[string]string   // every refresh token ever issued -> its session id
	badChallenge  bool
	deviceChall   string // PKCE challenge of the pending device authorization
	devicePending int    // device polls still answered authorization_pending
	deviceCalls   int    // device token requests so far

	clock         func() time.Time
	access        time.Duration // lifetime of an access and ID token
	idle          time.Duration // how long a session lives unused; 0 = for ever
	rotate        bool
	down          bool
	keysStatus    int              // when not 0, the signing key endpoint answers with this status
	keysHandler   http.HandlerFunc // when set, answers the signing key endpoint
	tokenDelay    time.Duration    // the token endpoint answers this long after it has acted
	wrongKey      *rsa.PrivateKey  // when set, ID tokens are signed with it under the published kid
	noRefresh     bool             // the code grant issues no refresh token
	omitRefreshID bool             // the refresh grant issues no ID token
	lastHint      string

	refreshed, revoked, loggedOut atomic.Int64
}

// session is one login at the issuer: a refresh token chain that ends together.
type session struct {
	alive    bool
	refresh  string // the current refresh token
	lastUsed time.Time
	clientID string
}

// grant is an authorization code the authorize endpoint issued.
type grant struct{ challenge, nonce, clientID, redirect string }

// New starts an issuer that serves until the test ends.
func New(t testing.TB) *Issuer {
	t.Helper()
	i := &Issuer{srv: &oidctest.Server{}, grants: map[string]grant{}, sessions: map[string]*session{}, tokens: map[string]string{},
		clock: time.Now, access: time.Hour}
	i.Rotate(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if i.isDown() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		if code, h := i.keysAnswer(); r.URL.Path == "/keys" && h != nil {
			h(w, r)
			return
		} else if r.URL.Path == "/keys" && code != 0 {
			http.Error(w, "no keys", code)
			return
		}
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
		case "/revoke":
			i.revoke(w, r)
			return
		case "/logout":
			i.logout(w, r)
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

// Token signs RS256 claims: iss, aud (Audience), sub ("alice"), typ ("Bearer") and exp (one
// hour ahead) default, and claims overrides or adds; a nil value removes the
// claim.
func (i *Issuer) Token(t testing.TB, claims map[string]any) string {
	t.Helper()
	c := map[string]any{"iss": i.URL, "aud": Audience, "sub": "alice", "typ": "Bearer", "exp": time.Now().Add(time.Hour).Unix()}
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
	key := i.key
	if i.wrongKey != nil {
		key = i.wrongKey
	}
	return oidctest.SignIDToken(key, i.kid, oidc.RS256, payload)
}

// SetLogin sets extra claims (sub, groups, ...) for the ID tokens the token
// endpoint issues from then on; they override aud and nonce too.
func (i *Issuer) SetLogin(claims map[string]any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.login = claims
}

// SetDevicePending makes the next n device token requests answer
// authorization_pending.
func (i *Issuer) SetDevicePending(n int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.devicePending = n
}

// DeviceCalls is the number of device token requests made so far.
func (i *Issuer) DeviceCalls() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.deviceCalls
}

// BadChallenge reports whether a code was redeemed with a PKCE verifier that
// did not match its challenge.
func (i *Issuer) BadChallenge() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.badChallenge
}

// authorize is the authorization endpoint: it approves at once and redirects
// back with a one-time code (PKCE S256 only).
func (i *Issuer) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	code := rand.Text()
	i.mu.Lock()
	i.grants[code] = grant{q.Get("code_challenge"), q.Get("nonce"), q.Get("client_id"), q.Get("redirect_uri")}
	i.mu.Unlock()
	v := back.Query()
	v.Set("code", code)
	v.Set("state", q.Get("state"))
	back.RawQuery = v.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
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
	doc["revocation_endpoint"] = i.URL + "/revoke"
	doc["end_session_endpoint"] = i.URL + "/logout"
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

// nextLocked returns a distinct token string; i.mu must be held.
func (i *Issuer) nextLocked(prefix string) string {
	i.n++
	return fmt.Sprintf("%s%d", prefix, i.n)
}

// seconds is d in whole seconds, at least 1: the wire format of expires_in.
func seconds(d time.Duration) int64 { return max(1, int64(math.Ceil(d.Seconds()))) }

// newSessionLocked starts a login session and issues its first refresh token;
// i.mu must be held.
func (i *Issuer) newSessionLocked(clientID string) (string, *session) {
	id := i.nextLocked("session-")
	s := &session{alive: true, lastUsed: i.clock(), clientID: clientID}
	i.sessions[id] = s
	s.refresh = i.nextLocked("refresh-")
	i.tokens[s.refresh] = id
	return id, s
}

// token is the token endpoint for the code, device and refresh grants. A code
// is redeemed once, checking the PKCE verifier and redirect_uri; the code grant
// also returns an ID token whose aud is the client (SetLogin adds claims).
// Every answer carries an access token that expires after the access lifetime
// (an hour unless SetLifetimes says otherwise) and, unless NoRefreshToken is
// set, a refresh token. The refresh grant answers with the current SetLogin
// claims in a new ID token, rotates the refresh token when SetRotation is on
// (using an old one then ends the whole session, as Keycloak's does), and fails
// with invalid_grant for a session that was ended, revoked or idle too long.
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
	body := map[string]any{"token_type": "Bearer", "expires_in": seconds(i.access)}
	var idClaims map[string]any
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		g, ok := i.grants[r.PostForm.Get("code")]
		delete(i.grants, r.PostForm.Get("code"))
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge || r.PostForm.Get("redirect_uri") != g.redirect {
			i.badChallenge = i.badChallenge || ok
			i.mu.Unlock()
			fail("invalid_grant")
			return
		}
		_, s := i.newSessionLocked(g.clientID)
		if !i.noRefresh {
			body["refresh_token"] = s.refresh
		}
		idClaims = i.idClaimsLocked(g.clientID, g.nonce)
	case "urn:ietf:params:oauth:grant-type:device_code":
		i.deviceCalls++
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if r.PostForm.Get("device_code") != "dev-1" || i.deviceChall == "" || base64.RawURLEncoding.EncodeToString(sum[:]) != i.deviceChall {
			i.badChallenge = i.badChallenge || r.PostForm.Get("device_code") == "dev-1"
			i.mu.Unlock()
			fail("invalid_grant")
			return
		}
		if i.devicePending > 0 {
			i.devicePending--
			i.mu.Unlock()
			fail("authorization_pending")
			return
		}
		_, s := i.newSessionLocked(r.PostForm.Get("client_id"))
		body["refresh_token"] = s.refresh
	case "refresh_token":
		old := r.PostForm.Get("refresh_token")
		s := i.sessions[i.tokens[old]]
		switch {
		case s == nil || !s.alive:
			i.mu.Unlock()
			fail("invalid_grant")
			return
		case i.rotate && s.refresh != old: // a spent token: Keycloak ends the session
			s.alive = false
			i.mu.Unlock()
			fail("invalid_grant")
			return
		case i.idle > 0 && !i.clock().Before(s.lastUsed.Add(i.idle)):
			s.alive = false
			i.mu.Unlock()
			fail("invalid_grant")
			return
		}
		s.lastUsed = i.clock()
		if i.rotate {
			s.refresh = i.nextLocked("refresh-")
			i.tokens[s.refresh] = i.tokens[old]
		}
		body["refresh_token"] = s.refresh
		i.refreshed.Add(1)
		if !i.omitRefreshID {
			idClaims = i.idClaimsLocked(s.clientID, "")
		}
	default:
		i.mu.Unlock()
		fail("unsupported_grant_type")
		return
	}
	if i.idle > 0 {
		body["refresh_expires_in"] = seconds(i.idle)
	}
	body["access_token"] = i.nextLocked("access-")
	i.mu.Unlock()
	if idClaims != nil {
		body["id_token"] = i.Token(t, idClaims)
	}
	i.mu.Lock()
	delay := i.tokenDelay
	i.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// idClaimsLocked are the claims of an ID token for clientID: exp one access
// lifetime from the issuer's clock, then the SetLogin claims; i.mu must be held.
func (i *Issuer) idClaimsLocked(clientID, nonce string) map[string]any {
	now := i.clock()
	c := map[string]any{"aud": clientID, "exp": now.Add(i.access).Unix(), "iat": now.Unix()}
	if nonce != "" {
		c["nonce"] = nonce
	}
	for k, v := range i.login {
		c[k] = v
	}
	return c
}

// revoke is the revocation endpoint (RFC 7009): it ends the one session the
// refresh token belongs to, as Keycloak 26 does, and answers 200 whatever the token.
func (i *Issuer) revoke(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	i.mu.Lock()
	// Only the current refresh token ends the session: a spent one is no token
	// at all, and a revocation of it leaves the rotated one usable.
	if s := i.sessions[i.tokens[r.PostForm.Get("token")]]; s != nil && s.refresh == r.PostForm.Get("token") {
		s.alive = false
	}
	i.mu.Unlock()
	i.revoked.Add(1)
}

// logout is the end session endpoint: it records the id_token_hint.
func (i *Issuer) logout(w http.ResponseWriter, r *http.Request) {
	i.mu.Lock()
	i.lastHint = r.URL.Query().Get("id_token_hint")
	i.mu.Unlock()
	i.loggedOut.Add(1)
	_, _ = w.Write([]byte("logged out"))
}

func (i *Issuer) isDown() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.down
}

// SetClock sets the clock of token expiry and session idleness (time.Now at first).
func (i *Issuer) SetClock(now func() time.Time) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.clock = now
}

// SetLifetimes sets how long an access token and an ID token live and how long
// a login session lives unused (the refresh_expires_in of every answer; 0 means
// for ever and no refresh_expires_in). The defaults are an hour and 0.
func (i *Issuer) SetLifetimes(access, idle time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.access, i.idle = access, idle
}

// SetRotation makes every refresh return a new refresh token and the old one
// unusable: using it again ends the whole session.
func (i *Issuer) SetRotation(on bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.rotate = on
}

// EndSessions ends every login session, as an administrator or the idle
// timeout of the identity provider does: their next refresh is invalid_grant.
func (i *Issuer) EndSessions() {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, s := range i.sessions {
		s.alive = false
	}
}

// SetDown makes every endpoint answer 503 until it is called with false.
func (i *Issuer) SetDown(down bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.down = down
}

// NoRefreshToken makes the code grant issue no refresh token.
func (i *Issuer) NoRefreshToken(on bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.noRefresh = on
}

// OmitRefreshIDToken makes the refresh grant answer without an ID token (OIDC
// Core 12.2 allows that).
func (i *Issuer) OmitRefreshIDToken(on bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.omitRefreshID = on
}

// Refreshes is how many refresh grants succeeded.
func (i *Issuer) Refreshes() int { return int(i.refreshed.Load()) }

// Revokes is how many revocation requests came in.
func (i *Issuer) Revokes() int { return int(i.revoked.Load()) }

// Logouts is how many requests the end session endpoint got.
func (i *Issuer) Logouts() int { return int(i.loggedOut.Load()) }

// LogoutHint is the id_token_hint of the last end session request.
func (i *Issuer) LogoutHint() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.lastHint
}

func (i *Issuer) keysAnswer() (int, http.HandlerFunc) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.keysStatus, i.keysHandler
}

// SetKeysHandler makes only the signing key endpoint answer with h (a 200 that
// stalls, breaks off or is not a key set; nil restores it).
func (i *Issuer) SetKeysHandler(h http.HandlerFunc) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keysHandler = h
}

// SetTokenDelay makes the token endpoint answer d after it has acted, so that
// a refresh token is spent (and rotated) while its caller is still waiting.
func (i *Issuer) SetTokenDelay(d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.tokenDelay = d
}

// SignWithWrongKey makes the ID tokens carry the published kid but a signature
// of a key the key set does not hold (a bad signature with healthy keys).
func (i *Issuer) SignWithWrongKey(t testing.TB, on bool) {
	t.Helper()
	var key *rsa.PrivateKey
	if on {
		var err error
		if key, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			t.Fatal(err)
		}
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.wrongKey = key
}

// LiveSessions is how many login sessions can still be refreshed.
func (i *Issuer) LiveSessions() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	n := 0
	for _, s := range i.sessions {
		if s.alive {
			n++
		}
	}
	return n
}

// SetKeysStatus makes only the signing key endpoint answer with that status (a
// proxy's 404, a rate limit's 429, an outage's 503; 0 restores it); the token
// endpoint keeps working. Rotate first, so the keys are not already cached.
func (i *Issuer) SetKeysStatus(code int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keysStatus = code
}

// SetKeysDown is SetKeysStatus(503), or 0 when down is false.
func (i *Issuer) SetKeysDown(down bool) {
	if down {
		i.SetKeysStatus(http.StatusServiceUnavailable)
		return
	}
	i.SetKeysStatus(0)
}
