package login_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/login"
	"github.com/szymonrychu/any-rag/internal/login/logintest"
)

type env struct {
	clock *logintest.Clock
	iss   *logintest.Issuer
	cache *login.Cache
}

// newEnv has an issuer whose access tokens last 60s and a cache that holds one login of remote.
func newEnv(t *testing.T) *env {
	t.Helper()
	clock := &logintest.Clock{}
	e := &env{clock: clock, iss: logintest.New(t, clock), cache: newCache(t)}
	if err := e.cache.Save(remote, e.iss.Login()); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) source(remote string) *login.Source {
	return login.NewSource(e.cache, remote, e.iss.Params(), login.WithClock(e.clock.Now))
}

func TestSourceOutlivesManyTokenLifetimes(t *testing.T) {
	e := newEnv(t)
	s := e.source(remote)
	for range 10 {
		e.clock.Advance(45 * time.Second)
		tok, err := s.Token(context.Background())
		if err != nil || !e.iss.Valid(tok) {
			t.Fatalf("token %q valid=%v err %v", tok, e.iss.Valid(tok), err)
		}
	}
	if n := e.iss.Refreshes(); n != 10 {
		t.Fatalf("refreshes %d, want one per expiry", n)
	}
	before := e.iss.Refreshes()
	if _, err := s.Token(context.Background()); err != nil || e.iss.Refreshes() != before {
		t.Fatalf("a token with time left was refreshed again: %v", err)
	}
}

func TestTwoSourcesOnOneCacheUseEachRefreshTokenOnce(t *testing.T) {
	e := newEnv(t)
	a, b := e.source(remote), e.source(remote)
	for round := 1; round <= 8; round++ {
		e.clock.Advance(45 * time.Second)
		var wg sync.WaitGroup
		for _, s := range []*login.Source{a, b, a, b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if tok, err := s.Token(context.Background()); err != nil || !e.iss.Valid(tok) {
					t.Errorf("round %d: token %q err %v", round, tok, err)
				}
			}()
		}
		wg.Wait()
		if n := e.iss.Refreshes(); n != round {
			t.Fatalf("round %d: %d refreshes, want one", round, n)
		}
	}
}

func TestRefreshOfOneRemoteKeepsTheOther(t *testing.T) {
	e := newEnv(t)
	const other = "https://other.example.com"
	if err := e.cache.Save(other, e.iss.Login()); err != nil {
		t.Fatal(err)
	}
	a, b := e.source(remote), e.source(other)
	for range 5 {
		e.clock.Advance(45 * time.Second)
		var wg sync.WaitGroup
		for _, s := range []*login.Source{a, b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := s.Token(context.Background()); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
	}
	for _, r := range []string{remote, other} {
		if got, ok, err := e.cache.Load(r); err != nil || !ok || !e.iss.Valid(got.AccessToken) {
			t.Fatalf("%s: %+v %v %v", r, got, ok, err)
		}
	}
}

func TestConcurrentCallsInOneProcessRefreshOnce(t *testing.T) {
	e := newEnv(t)
	s := e.source(remote)
	e.clock.Advance(50 * time.Second)
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Token(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := e.iss.Refreshes(); n != 1 {
		t.Fatalf("%d refreshes, want 1", n)
	}
}

func TestTransientRefreshFailureKeepsUsingAValidToken(t *testing.T) {
	e := newEnv(t)
	s := e.source(remote)
	first, err := s.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	e.iss.SetDown(true)
	e.clock.Advance(40 * time.Second) // 20s left: inside the refresh skew, not expired
	if tok, err := s.Token(context.Background()); err != nil || tok != first {
		t.Fatalf("want the old token while the issuer is down, got %q %v", tok, err)
	}
	e.clock.Advance(30 * time.Second) // expired
	if _, err := s.Token(context.Background()); err == nil || errors.Is(err, login.ErrLoginRequired) {
		t.Fatalf("an expired token and an issuer that is down must be a plain error, got %v", err)
	}
	e.iss.SetDown(false)
	if tok, err := s.Token(context.Background()); err != nil || !e.iss.Valid(tok) {
		t.Fatalf("no recovery: %q %v", tok, err)
	}
}

func TestEndedSessionNeedsLoginAndANewLoginIsPickedUp(t *testing.T) {
	e := newEnv(t)
	s := e.source(remote)
	e.iss.SetEnded(true)
	e.clock.Advance(2 * time.Minute)
	for range 2 {
		if _, err := s.Token(context.Background()); !errors.Is(err, login.ErrLoginRequired) {
			t.Fatalf("want ErrLoginRequired, got %v", err)
		}
	}
	e.iss.SetEnded(false)
	fresh := e.iss.Login()
	if err := e.cache.Save(remote, fresh); err != nil {
		t.Fatal(err)
	}
	if tok, err := s.Token(context.Background()); err != nil || tok != fresh.AccessToken {
		t.Fatalf("the new login was not picked up: %q %v", tok, err)
	}
}

func TestSourceWithNothingCachedGivesNoToken(t *testing.T) {
	e := newEnv(t)
	s := e.source("https://other.example.com")
	if tok, err := s.Token(context.Background()); err != nil || tok != "" {
		t.Fatalf("%q %v", tok, err)
	}
	if err := e.cache.Save("https://other.example.com", e.iss.Login()); err != nil {
		t.Fatal(err)
	}
	if tok, err := s.Token(context.Background()); err != nil || tok == "" {
		t.Fatalf("a login made later was not picked up: %q %v", tok, err)
	}
}

func TestSourceNeedsLoginWithoutRefreshTokenOrForAnotherIssuer(t *testing.T) {
	for name, mod := range map[string]func(*login.Entry){
		"no refresh token": func(e *login.Entry) { e.RefreshToken = "" },
		"other issuer":     func(e *login.Entry) { e.Issuer = "https://other-idp.example.com" },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			got, _, _ := e.cache.Load(remote)
			mod(&got)
			if err := e.cache.Save(remote, got); err != nil {
				t.Fatal(err)
			}
			e.clock.Advance(2 * time.Minute)
			if _, err := e.source(remote).Token(context.Background()); !errors.Is(err, login.ErrLoginRequired) {
				t.Fatalf("got %v", err)
			}
			if e.iss.Refreshes() != 0 {
				t.Fatal("the refresh token was sent")
			}
		})
	}
}

func TestSourceLockWaitIsBoundedByContext(t *testing.T) {
	e := newEnv(t)
	unlock, err := e.cache.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	e.clock.Advance(2 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := e.source(remote).Token(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestRefusedTokenGetsANewerOne(t *testing.T) {
	e := newEnv(t)
	s := e.source(remote)
	first, _ := s.Token(context.Background())
	// Another process refreshed: no refresh of ours.
	other := e.source(remote)
	e.clock.Advance(50 * time.Second)
	moved, err := other.Token(context.Background())
	if err != nil || moved == first {
		t.Fatalf("setup: %q %v", moved, err)
	}
	n := e.iss.Refreshes()
	if tok, err := s.Newer(context.Background(), first); err != nil || tok != moved || e.iss.Refreshes() != n {
		t.Fatalf("got %q %v, refreshes %d to %d", tok, err, n, e.iss.Refreshes())
	}
	// The cache holds only the refused token: one refresh, although it has time left.
	if tok, err := s.Newer(context.Background(), moved); err != nil || tok == moved || e.iss.Refreshes() != n+1 {
		t.Fatalf("got %q %v, refreshes %d", tok, err, e.iss.Refreshes())
	}
}

func TestSourceWithNothingCachedCreatesNothingAndNeedsNoWritableDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory modes do not stop this user")
	}
	ro := t.TempDir()
	if err := os.Chmod(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(ro, 0o700) }()
	e := newEnv(t)
	c := login.NewCache(filepath.Join(ro, "sub", "tokens.json"))
	s := login.NewSource(c, remote, e.iss.Params(), login.WithClock(e.clock.Now))
	if tok, err := s.Token(context.Background()); err != nil || tok != "" {
		t.Fatalf("%q %v", tok, err)
	}
	if ents, _ := os.ReadDir(ro); len(ents) != 0 {
		t.Fatalf("created %v", ents)
	}
}

func TestLogoutRacingARefreshLeavesNoLiveRefreshToken(t *testing.T) {
	for range 20 {
		e := newEnv(t)
		s := e.source(remote)
		e.clock.Advance(50 * time.Second)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = s.Token(context.Background()) }()
		go func() {
			defer wg.Done()
			if _, _, err := login.Logout(context.Background(), e.cache, remote, e.iss.Params()); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		if _, ok, _ := e.cache.Load(remote); ok || e.iss.Live() != 0 {
			t.Fatalf("cached=%v live=%d", ok, e.iss.Live())
		}
	}
}

func TestLogoutInAnotherProcessIsSeenByTheNextCall(t *testing.T) {
	e := newEnv(t)
	s := e.source(remote)
	if tok, err := s.Token(context.Background()); err != nil || tok == "" {
		t.Fatalf("first call: %q %v", tok, err)
	}
	// another process logs out; the token this one handed out is still fresh
	if gone, _, err := login.Logout(context.Background(), e.cache, remote, e.iss.Params()); err != nil || !gone {
		t.Fatalf("logout: %v %v", gone, err)
	}
	if tok, err := s.Token(context.Background()); err != nil || tok != "" {
		t.Errorf("after the logout: %q %v, want no token", tok, err)
	}
}

func TestNewLoginInAnotherProcessIsSeenByTheNextCall(t *testing.T) {
	e := newEnv(t)
	s := e.source(remote)
	if _, err := s.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	fresh := e.iss.Login()
	if err := e.cache.Save(remote, fresh); err != nil {
		t.Fatal(err)
	}
	if tok, err := s.Token(context.Background()); err != nil || tok != fresh.AccessToken {
		t.Errorf("after the new login: %q %v, want %q", tok, err, fresh.AccessToken)
	}
}

// slowDoer delays every request by d.
type slowDoer struct{ d time.Duration }

func (s slowDoer) RoundTrip(r *http.Request) (*http.Response, error) {
	select {
	case <-time.After(s.d):
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestRefreshUnderTheLockHasOneBudgetOverDiscoveryAndTokenCall(t *testing.T) {
	if 2*login.RefreshBudget > login.LockWait {
		t.Fatalf("budget %s is not safely under the lock wait %s", login.RefreshBudget, login.LockWait)
	}
	e := newEnv(t)
	p := e.iss.Params()
	p.HTTP = &http.Client{Transport: slowDoer{200 * time.Millisecond}, Timeout: 30 * time.Second}
	s := login.NewSource(e.cache, remote, p, login.WithClock(e.clock.Now))
	login.SetRefreshBudget(s, 300*time.Millisecond) // discovery and the token call take 400 ms together
	e.clock.Advance(2 * time.Minute)
	start := time.Now()
	if _, err := s.Token(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want the budget to run out", err)
	}
	if d := time.Since(start); d > 380*time.Millisecond {
		t.Errorf("the refresh took %s", d)
	}
	unlock, err := e.cache.Lock(context.Background()) // the lock was let go
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}
