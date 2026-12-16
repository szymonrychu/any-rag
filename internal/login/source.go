package login

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

const (
	// refreshSkew is how long before its expiry a token is replaced.
	refreshSkew = 30 * time.Second
	// refreshBudget bounds the whole refresh (discovery and token call) that
	// runs under the cache lock; the others wait lockWait for the lock, so the
	// refresh must end well inside it.
	refreshBudget = lockWait / 2
)

// Source hands out the access token cached for one remote, per call. It
// refreshes under the cache's lock file and re-reads the cache first, so
// several processes share one login and each refresh token is used once.
type Source struct {
	cache  *Cache
	remote string
	p      Params
	now    func() time.Time
	budget time.Duration // the whole refresh under the lock

	mu sync.Mutex // one refresh at a time in this process
}

// SourceOption customises NewSource.
type SourceOption func(*Source)

// WithClock replaces the time source (tests).
func WithClock(now func() time.Time) SourceOption { return func(s *Source) { s.now = now } }

// NewSource returns the token source of remote.
func NewSource(c *Cache, remote string, p Params, opts ...SourceOption) *Source {
	s := &Source{cache: c, remote: remote, p: p, now: time.Now, budget: refreshBudget}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Token returns the access token to send now: "" with a nil error when
// nothing is cached, ErrLoginRequired when the login cannot be used any more.
// The cache is looked at again on the next call, so a new login is picked up.
func (s *Source) Token(ctx context.Context) (string, error) { return s.get(ctx, "") }

// Newer is Token for a caller whose token was refused: it returns another
// token, one a different process may have fetched already, else one refreshed
// now.
func (s *Source) Newer(ctx context.Context, refused string) (string, error) {
	return s.get(ctx, refused)
}

func (s *Source) fresh(e Entry) bool {
	return e.AccessToken != "" && (e.Expiry.IsZero() || e.Expiry.Sub(s.now()) > refreshSkew)
}

func (s *Source) get(ctx context.Context, refused string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The cache file is read on every call, never remembered: a logout or a new
	// login in another process counts at once. Read without the lock first:
	// nothing cached must not create files, and a fresh token needs no refresh.
	e, ok, err := s.cache.Load(s.remote)
	if err != nil || !ok {
		return "", err
	}
	if e.AccessToken != refused && s.fresh(e) {
		return e.AccessToken, nil
	}
	unlock, err := s.cache.Lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	// Another process may have refreshed, or logged out, while we waited.
	if e, ok, err = s.cache.Load(s.remote); err != nil || !ok {
		return "", err
	}
	if e.AccessToken != refused && s.fresh(e) {
		return e.AccessToken, nil
	}
	// A refresh token goes only to the issuer that minted it, never to
	// whatever the config names now.
	if e.RefreshToken == "" || s.p.Issuer == "" || s.p.ClientID == "" || e.Issuer != trimURL(s.p.Issuer) {
		return "", ErrLoginRequired
	}
	// Once started, a refresh finishes whatever ctx does: the old refresh
	// token may be spent already, and the new one must reach the cache. One
	// budget covers discovery and the token call, so the lock is held for less
	// than the others wait for it.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.budget)
	defer cancel()
	n, err := s.refresh(rctx, e)
	if errors.Is(err, ErrLoginRequired) {
		return "", err
	}
	if err != nil {
		if e.AccessToken != refused && (e.Expiry.IsZero() || e.Expiry.After(s.now())) {
			return e.AccessToken, nil // not expired yet: the issuer being down is no reason to fail
		}
		return "", err
	}
	if err := s.cache.put(s.remote, n); err != nil {
		return "", err
	}
	return n.AccessToken, nil
}

func (s *Source) refresh(ctx context.Context, e Entry) (Entry, error) {
	cfg, err := s.p.config(ctx, "")
	if err != nil {
		return Entry{}, err
	}
	t, err := cfg.TokenSource(s.p.ctx(ctx), &oauth2.Token{RefreshToken: e.RefreshToken}).Token()
	if err != nil {
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.ErrorCode == "invalid_grant" {
			return Entry{}, ErrLoginRequired
		}
		return Entry{}, fmt.Errorf("token refresh: %w", err)
	}
	n := s.p.entry(t)
	if t.ExpiresIn > 0 {
		n.Expiry = s.now().Add(time.Duration(t.ExpiresIn) * time.Second)
	}
	if n.RefreshToken == "" {
		n.RefreshToken = e.RefreshToken
	}
	return n, nil
}

// Revoke tells the issuer to forget the refresh token of e (RFC 7009). The
// token goes only to the issuer that minted it.
func Revoke(ctx context.Context, p Params, e Entry) error {
	if e.RefreshToken == "" {
		return nil
	}
	if e.Issuer != trimURL(p.Issuer) || p.ClientID == "" {
		return fmt.Errorf("the refresh token was issued by %s, not by the configured issuer", e.Issuer)
	}
	d, err := p.discover(ctx)
	if err != nil {
		return err
	}
	if d.Revocation == "" {
		return errors.New("the identity provider has no revocation_endpoint")
	}
	form := url.Values{"client_id": {p.ClientID}, "token": {e.RefreshToken}, "token_type_hint": {"refresh_token"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Revocation, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.client().Do(req)
	if err != nil {
		return fmt.Errorf("token revocation: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("token revocation: %s answered %d", d.Revocation, resp.StatusCode)
	}
	return nil
}

// Logout revokes the refresh token of remote at its issuer and deletes the
// entry, all under the cache lock so that a refresh in another process cannot
// slip in between. A failed revocation (revokeErr) does not stop the delete.
func Logout(ctx context.Context, c *Cache, remote string, p Params) (gone bool, revokeErr, err error) {
	unlock, err := c.Lock(ctx)
	if err != nil {
		return false, nil, err
	}
	defer unlock()
	e, ok, err := c.Load(remote)
	if err != nil || !ok {
		return false, nil, err
	}
	revokeErr = Revoke(ctx, p, e)
	gone, err = c.remove(remote)
	return gone, revokeErr, err
}
