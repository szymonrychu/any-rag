package oidcsession_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/oidcsession"
)

func TestSessionOutlivesManyAccessTokens(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.want(200, "/who")
	for range 16 { // over ten minutes of use, past the 10 minute idle time
		r.clock.Add(40 * time.Second)
		if body := r.want(200, "/who"); !strings.HasPrefix(body, "alice eng") {
			t.Fatalf("body %q", body)
		}
	}
	if n := r.iss.Refreshes(); n < 8 {
		t.Errorf("only %d refreshes in 10 minutes of use", n)
	}
}

func TestFreshSessionNeedsNoRefresh(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(40 * time.Second) // before refresh_at (45 s of 60)
	r.want(200, "/who")
	if r.iss.Refreshes() != 0 {
		t.Errorf("refreshed %d times before the lead", r.iss.Refreshes())
	}
}

func TestIdleSessionEndsWithoutAnyCall(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(11 * time.Minute) // past refresh_expires_in
	r.want(401, "/who")
	if r.iss.Refreshes() != 0 {
		t.Error("an idle session called the issuer")
	}
}

func TestEndedByTheIssuerWipesTheTokens(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.iss.EndSessions()
	r.clock.Add(50 * time.Second)
	r.want(401, "/who")
	id := idOf(t, r)
	rec, _, _ := r.store.Get(t.Context(), id)
	if rec.EndedAt.IsZero() {
		t.Fatal("the row is not marked ended")
	}
	if strings.Contains(openData(t, r, rec), "refresh-") || strings.Contains(openData(t, r, rec), `"r"`) {
		t.Error("an ended row still holds tokens")
	}
	r.want(401, "/who") // and stays ended
	if _, ok := originOf(r); !ok {
		t.Error("the identity of the ended session is not kept for the form page")
	}
}

func TestTwoReplicasRefreshOnce(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(50 * time.Second)
	var wg sync.WaitGroup
	codes := make([]int, 20)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, r.srv.URL+"/who", nil)
			req.Header.Set("X-Mgr", []string{"0", "1"}[i%2])
			resp, err := r.client.Do(req)
			if err != nil {
				codes[i] = -1
				return
			}
			_ = resp.Body.Close()
			codes[i] = resp.StatusCode
		}()
	}
	wg.Wait()
	for i, c := range codes {
		if c != 200 {
			t.Errorf("request %d = %d", i, c)
		}
	}
	if n := r.iss.Refreshes(); n != 1 {
		t.Errorf("%d refreshes, want 1 (a second use of a rotated token would end the session)", n)
	}
	r.want(200, "/who")
}

func TestLeaseLoserWithAFreshIdentityDoesNotWait(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(50 * time.Second) // past refresh_at, before expiry
	rec, _, _ := r.store.Get(t.Context(), idOf(t, r))
	if ok, _ := r.store.Lease(t.Context(), rec.ID, rec.Version, r.clock.Now(), r.clock.Now().Add(10*time.Second)); !ok {
		t.Fatal("lease")
	}
	start := time.Now()
	r.want(200, "/who")
	if time.Since(start) > time.Second || r.iss.Refreshes() != 0 {
		t.Errorf("took %s, %d refreshes", time.Since(start), r.iss.Refreshes())
	}
}

func TestLeaseLoserWithAnOldIdentityWaitsForTheLeaseToRunOut(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(61 * time.Second) // expired
	rec, _, _ := r.store.Get(t.Context(), idOf(t, r))
	if ok, _ := r.store.Lease(t.Context(), rec.ID, rec.Version, r.clock.Now(), r.clock.Now().Add(10*time.Second)); !ok {
		t.Fatal("lease")
	}
	go func() { time.Sleep(200 * time.Millisecond); r.clock.Add(11 * time.Second) }() // the holder died
	r.want(200, "/who")
	if r.iss.Refreshes() != 1 {
		t.Errorf("refreshes = %d, want 1", r.iss.Refreshes())
	}
}

func TestRestartKeepsTheSession(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(50 * time.Second)
	r.want(200, "/who", "X-Mgr", "0")
	r.want(200, "/who", "X-Mgr", "1") // another process, same database: no second refresh
	if r.iss.Refreshes() != 1 {
		t.Errorf("refreshes = %d", r.iss.Refreshes())
	}
}

func TestIssuerDownBeforeExpiryIsInvisibleAndAfterItIs503ThenRecovers(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(50 * time.Second)
	r.iss.SetDown(true)
	r.want(200, "/who") // refresh failed, identity still valid
	r.clock.Add(5 * time.Second)
	r.want(200, "/who") // still before its expiry (55 s of 60 after the first 50: now 55 + ...)
	r.clock.Add(30 * time.Second)
	r.want(200, "/who") // 85 s: past expiry, within the skew
	r.clock.Add(10 * time.Second)
	r.want(503, "/who") // past expiry and skew
	r.want(503, "/who")
	if strings.Contains(r.logs.String(), "refresh-") {
		t.Error("a token is in the log")
	}
	r.iss.SetDown(false)
	r.clock.Add(6 * time.Second) // the retry time
	r.want(200, "/who")          // the session was kept
	r.want(200, "/who")
}

func TestTransientFailureRetriesOnlyEveryFiveSeconds(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(50 * time.Second)
	r.iss.SetDown(true)
	r.want(200, "/who")
	r.iss.SetDown(false)
	r.want(200, "/who") // 0 s later: no new attempt yet
	if r.iss.Refreshes() != 0 {
		t.Error("retried at once")
	}
	r.clock.Add(5 * time.Second)
	r.want(200, "/who")
	if r.iss.Refreshes() != 1 {
		t.Errorf("refreshes = %d, want 1", r.iss.Refreshes())
	}
}

func TestGroupRemovedAtTheIssuerShowsAtTheNextRefresh(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.iss.SetLogin(map[string]any{"sub": "alice", "groups": []string{"ops"}})
	r.want(200, "/who")
	if body := r.want(200, "/who"); !strings.HasPrefix(body, "alice eng") {
		t.Fatalf("before the refresh: %q", body)
	}
	r.clock.Add(50 * time.Second)
	if body := r.want(200, "/who"); !strings.HasPrefix(body, "alice ops ") {
		t.Errorf("after the refresh: %q", body)
	}
}

func TestRefreshAnswerThatProvesNothingEndsTheSession(t *testing.T) {
	for name, tweak := range map[string]func(*rig){
		"no id token":    func(r *rig) { r.iss.OmitRefreshIDToken(true) },
		"another sub":    func(r *rig) { r.iss.SetLogin(map[string]any{"sub": "mallory", "groups": []string{"eng"}}) },
		"map refuses it": func(r *rig) { r.iss.SetLogin(map[string]any{"sub": "alice", "groups": []any{}, "bad": true}) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, func(_ *rig, c *oidcsession.Config) {
				if name == "map refuses it" {
					inner := c.Map
					c.Map = func(cl map[string]any, s string) (json.RawMessage, error) {
						if cl["bad"] == true {
							return nil, errors.New("no")
						}
						return inner(cl, s)
					}
				}
			})
			r.login("/")
			tweak(r)
			r.clock.Add(50 * time.Second)
			r.want(401, "/who")
			rec, _, _ := r.store.Get(t.Context(), idOf(t, r))
			if rec.EndedAt.IsZero() || strings.Contains(openData(t, r, rec), "refresh-") {
				t.Errorf("row %+v is not ended and wiped", rec)
			}
		})
	}
}

func TestUnverifiableIDTokenBecauseKeysAreDownKeepsTheNewRefreshToken(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.iss.Rotate(t) // a new kid the manager has not cached
	r.iss.SetKeysDown(true)
	r.clock.Add(50 * time.Second)
	r.want(200, "/who") // the old identity, no end
	r.iss.SetKeysDown(false)
	r.clock.Add(6 * time.Second)
	r.want(200, "/who") // the saved new refresh token still works (rotation is on)
	if r.iss.Refreshes() != 2 {
		t.Errorf("refreshes = %d, want 2", r.iss.Refreshes())
	}
}

func TestAnyAnswerButOKFromTheKeysEndpointIsTransient(t *testing.T) {
	for _, code := range []int{404, 429, 403, 503} {
		r := newRig(t)
		r.login("/")
		r.iss.Rotate(t)
		r.iss.SetKeysStatus(code)
		r.clock.Add(50 * time.Second)
		r.want(200, "/who") // the old identity: a proxy or a rate limit does not end a session
		if rec, _, _ := r.store.Get(t.Context(), idOf(t, r)); !rec.EndedAt.IsZero() {
			t.Errorf("keys answered %d: the session was ended", code)
		}
	}
}

func TestSessionWithoutARefreshTokenEndsWithItsIdentity(t *testing.T) {
	r := newRig(t)
	r.iss.NoRefreshToken(true)
	r.login("/")
	r.clock.Add(59 * time.Second)
	r.want(200, "/who")
	r.clock.Add(2 * time.Second)
	r.want(401, "/who")
}

func TestBrowserGoingAwayDoesNotCancelARefresh(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(50 * time.Second)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/who", nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: "app_session", Value: r.cookie("app_session")})
	if _, err := r.mgrs[0].Current(req); err != nil {
		t.Fatalf("Current = %v", err)
	}
	if r.iss.Refreshes() != 1 {
		t.Errorf("refreshes = %d, want 1", r.iss.Refreshes())
	}
	r.want(200, "/who") // the new token was saved: no second refresh with the spent one
	if r.iss.Refreshes() != 1 {
		t.Errorf("refreshes = %d after, want 1", r.iss.Refreshes())
	}
}

func TestStoreErrorIsNotAMissingSession(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.store.fail.set(errors.New("database is down"))
	r.want(500, "/who")
	r.store.fail.set(nil)
	r.want(200, "/who")
}

func TestOldSealedCookieIsJustNoSession(t *testing.T) {
	r := newRig(t)
	u, _ := url.Parse(r.srv.URL)
	r.client.Jar.SetCookies(u, []*http.Cookie{{Name: "app_session", Value: "v1-sealed-cookie-of-the-old-version", Path: "/"}})
	r.want(401, "/who")
}

func TestPeekNeverRefreshesAndSeesAnotherReplicasRefresh(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(50 * time.Second)
	first := r.want(200, "/peek", "X-Mgr", "0")
	if r.iss.Refreshes() != 0 {
		t.Fatal("Peek refreshed")
	}
	r.want(200, "/who", "X-Mgr", "1") // the other replica refreshes
	if second := r.want(200, "/peek", "X-Mgr", "0"); second == first {
		t.Errorf("Peek did not see the refreshed expiry: %q", second)
	}
	r.clock.Add(2 * time.Minute) // nobody renewed
	r.want(502, "/peek")
	if r.iss.Refreshes() != 1 {
		t.Errorf("refreshes = %d, want 1", r.iss.Refreshes())
	}
	r.iss.EndSessions()
	r.want(401, "/who") // ended by the refresh attempt
	r.want(401, "/peek")
}

func TestRowCopiedUnderAnotherIdCannotBeOpened(t *testing.T) {
	r := newRig(t)
	r.login("/")
	rec, _, _ := r.store.Get(t.Context(), idOf(t, r))
	forged := rec
	forged.ID = oidcsession.HandleID("a-cookie-of-the-attacker")
	if err := r.store.Create(t.Context(), forged); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "app_session", Value: "a-cookie-of-the-attacker"})
	if _, err := r.mgrs[0].Current(req); !errors.Is(err, oidcsession.ErrNoSession) {
		t.Errorf("Current = %v, want ErrNoSession", err)
	}
	if _, err := r.mgrs[0].Peek(req); !errors.Is(err, oidcsession.ErrNoSession) {
		t.Errorf("Peek = %v, want ErrNoSession", err)
	}
	if _, ok := r.mgrs[0].Origin(req); ok {
		t.Error("Origin read a row sealed for another id")
	}
}

func TestRefreshLeadIsThirtySecondsOrAQuarterOfTheLifetime(t *testing.T) {
	for name, c := range map[string]struct {
		life        time.Duration
		before, due time.Duration // no refresh at before, one at due
	}{
		"short token: a quarter":    {20 * time.Second, 14 * time.Second, 16 * time.Second},  // lead 5 s
		"long token: thirty second": {5 * time.Minute, 269 * time.Second, 271 * time.Second}, // lead 30 s
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.iss.SetLifetimes(c.life, 30*time.Minute)
			r.login("/")
			r.clock.Add(c.before)
			r.want(200, "/who")
			if r.iss.Refreshes() != 0 {
				t.Fatalf("refreshed %s into a %s token", c.before, c.life)
			}
			r.clock.Add(c.due - c.before)
			r.want(200, "/who")
			if r.iss.Refreshes() != 1 {
				t.Errorf("refreshes = %d at %s of a %s token, want 1", r.iss.Refreshes(), c.due, c.life)
			}
		})
	}
}

func TestRequestContextEndingDuringTheTokenCallDoesNotCancelTheRefresh(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(50 * time.Second)
	r.iss.SetTokenDelay(400 * time.Millisecond)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for r.iss.Refreshes() == 0 { // the issuer has spent the refresh token and is slow to answer
			time.Sleep(5 * time.Millisecond)
		}
		cancel() // the browser goes away
	}()
	req := httptest.NewRequest(http.MethodGet, "/who", nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: "app_session", Value: r.cookie("app_session")})
	if _, err := r.mgrs[0].Current(req); err != nil {
		t.Fatalf("Current = %v", err)
	}
	r.iss.SetTokenDelay(0)
	r.clock.Add(50 * time.Second) // due again: the saved new refresh token is used, not the spent one
	r.want(200, "/who")
	if r.iss.Refreshes() != 2 || r.ended() {
		t.Errorf("refreshes = %d, ended = %v", r.iss.Refreshes(), r.ended())
	}
}

func TestMiddlewareLeavesTheRoutePatternOnTheOuterRequest(t *testing.T) {
	r := newRig(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /things/{id}", func(http.ResponseWriter, *http.Request) {})
	var got string
	outer := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mgrs[0].Middleware(mux).ServeHTTP(w, req)
		got = req.Pattern
	})
	outer.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/things/7", nil))
	if got != "GET /things/{id}" {
		t.Errorf("the outer request has pattern %q after the middleware, want the mux route", got)
	}
}
