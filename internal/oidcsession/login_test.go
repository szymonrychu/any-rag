package oidcsession_test

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/oidcsession"
)

// startTab begins a login and returns the callback URL the issuer answers with.
func (r *rig) startTab(next string) string {
	r.t.Helper()
	u := r.srv.URL + "/login?next=" + url.QueryEscape(next)
	for range 4 {
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		resp, err := r.client.Do(req)
		if err != nil {
			r.t.Fatal(err)
		}
		_ = resp.Body.Close()
		loc, _ := resp.Request.URL.Parse(resp.Header.Get("Location"))
		if loc.Path == redirectPath {
			return loc.String()
		}
		u = loc.String()
	}
	r.t.Fatal("no callback")
	return ""
}

func TestSeveralTabsCanSignInAtOnce(t *testing.T) {
	r := newRig(t)
	a, b := r.startTab("/a"), r.startTab("/b")
	pending := 0
	u, _ := url.Parse(r.srv.URL + redirectPath)
	for _, c := range r.client.Jar.Cookies(u) {
		if strings.HasPrefix(c.Name, "app_login_") {
			pending++
		}
	}
	if pending != 2 {
		t.Fatalf("%d pending login cookies, want 2", pending)
	}
	for next, cb := range map[string]string{"/b": b, "/a": a} {
		resp := r.walk(cb)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != next {
			t.Errorf("callback for %s = %d %q", next, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	r.want(200, "/who")
}

func TestLoginAttemptIsUsedOnceAndRefusesAWrongState(t *testing.T) {
	r := newRig(t)
	cb := r.startTab("/")
	bad := strings.Replace(cb, "state=", "state=x", 1)
	if resp := r.walk(bad); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("wrong state = %d", resp.StatusCode)
	}
	if resp := r.walk(cb); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("first use = %d", resp.StatusCode)
	}
	if resp := r.walk(cb); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("second use = %d, want 400", resp.StatusCode)
	}
}

func TestPendingLoginEndsAfterAnHour(t *testing.T) {
	r := newRig(t)
	cb := r.startTab("/")
	r.clock.Add(61 * time.Minute)
	if resp := r.walk(cb); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("late callback = %d, want 400", resp.StatusCode)
	}
}

func TestEveryLoginGetsANewHandleAndDeletesThePreviousRow(t *testing.T) {
	r := newRig(t)
	r.login("/")
	first := r.cookie("app_session")
	resp := r.login("/")
	second := r.cookie("app_session")
	if first == second || first == "" {
		t.Fatalf("the handle was kept: %q", second)
	}
	if resp.Header.Get("X-Previous") != "alice" {
		t.Errorf("previous subject %q", resp.Header.Get("X-Previous"))
	}
	if _, ok, _ := r.store.Get(t.Context(), oidcsession.HandleID(first)); ok {
		t.Error("the previous row was kept")
	}
	r.want(200, "/who")
}

func TestSessionCookieAttributes(t *testing.T) {
	r := newRig(t)
	resp := r.login("/")
	var c *http.Cookie
	for _, x := range resp.Cookies() {
		if x.Name == "app_session" {
			c = x
		}
	}
	if c == nil || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge != 400*24*3600 || len(c.Value) != 43 {
		t.Errorf("cookie %+v", c)
	}
}

func TestOldRowsArePurgedAtLogin(t *testing.T) {
	r := newRig(t)
	r.login("/")
	old := idOf(t, r)
	r.iss.EndSessions()
	r.clock.Add(50 * time.Second)
	r.want(401, "/who") // ended now
	r.clock.Add(25 * time.Hour)
	r.client.Jar, _ = cookiejar.New(nil) // another browser
	r.login("/")
	if _, ok, _ := r.store.Get(t.Context(), old); ok {
		t.Error("a row that ended a day ago was kept")
	}
}

func TestLogoutRevokesDeletesAndGoesToTheEndSessionEndpoint(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(50 * time.Second)
	r.want(200, "/who") // a rotated refresh token is current
	id := idOf(t, r)
	resp, _ := r.do(http.MethodPost, "/logout")
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc.String(), r.iss.URL+"/logout") ||
		loc.Query().Get("id_token_hint") == "" || loc.Query().Get("client_id") != "app" || loc.Query().Has("post_logout_redirect_uri") {
		t.Fatalf("logout = %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if r.iss.Revokes() != 1 {
		t.Errorf("revokes = %d", r.iss.Revokes())
	}
	if _, ok, _ := r.store.Get(t.Context(), id); ok {
		t.Error("the row was kept")
	}
	r.want(401, "/who")
	cleared := false
	for _, c := range resp.Cookies() {
		cleared = cleared || (c.Name == "app_session" && c.MaxAge < 0)
	}
	if !cleared {
		t.Error("cookie not cleared")
	}
}

func TestLogoutWithoutALiveSessionStillEndsTheIssuersSession(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.iss.EndSessions()
	r.clock.Add(50 * time.Second)
	r.want(401, "/who") // ended: its tokens are wiped
	for name, prep := range map[string]func(){
		"ended row":   func() {},
		"missing row": func() { _ = r.store.Delete(t.Context(), idOf(t, r)) },
		"no cookie":   func() { r.client.Jar, _ = cookiejar.New(nil) },
	} {
		prep()
		resp, _ := r.do(http.MethodPost, "/logout")
		loc, _ := url.Parse(resp.Header.Get("Location"))
		if !strings.HasPrefix(loc.String(), r.iss.URL+"/logout") || loc.Query().Get("client_id") != "app" || loc.Query().Has("id_token_hint") {
			t.Errorf("%s: Location %q, want the end session endpoint with client_id only", name, resp.Header.Get("Location"))
		}
	}
}

func TestLogoutSurvivesARevokeFailure(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.iss.SetDown(true)
	resp, _ := r.do(http.MethodPost, "/logout")
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("logout with the issuer down = %d", resp.StatusCode)
	}
	if !strings.Contains(r.logs.String(), "not revoked") {
		t.Error("the failed revoke was not logged")
	}
}

func TestSealAndOpenArePerPurposeAndPerKey(t *testing.T) {
	r := newRig(t)
	type v struct{ A string }
	s, err := r.mgrs[0].Seal("tenant", v{"x"})
	if err != nil {
		t.Fatal(err)
	}
	var got v
	if err := r.mgrs[1].Open("tenant", s, &got); err != nil || got.A != "x" {
		t.Errorf("round trip = %v %v", got, err)
	}
	if err := r.mgrs[0].Open("resend", s, &got); err == nil {
		t.Error("opened for another purpose")
	}
	if err := r.mgrs[0].Open("tenant", s[:len(s)-2], &got); err == nil {
		t.Error("opened a damaged value")
	}
}
