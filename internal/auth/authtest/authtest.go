// Package authtest runs an in-test OIDC issuer (discovery and JWKS) with a key
// generated per test, and mints tokens signed by it. Tests only.
package authtest

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
}

// New starts an issuer that serves until the test ends.
func New(t testing.TB) *Issuer {
	t.Helper()
	i := &Issuer{srv: &oidctest.Server{}}
	i.Rotate(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
