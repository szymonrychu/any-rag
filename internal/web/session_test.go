package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/config"
)

func wantAll(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(body, p) {
			t.Errorf("page lacks %q: %s", p, body)
		}
	}
}

func wantLoginRedirect(t *testing.T, name string, resp *http.Response) {
	t.Helper()
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/auth/login") {
		t.Errorf("%s: %d Location %q, want redirect to login", name, resp.StatusCode, resp.Header.Get("Location"))
	}
}

func (e *loginEnv) postRaw(t *testing.T, path string, form url.Values, hdr ...string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	return e.do(t, req)
}

func (e *loginEnv) do(t *testing.T, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp, b.String()
}

// shortToken is the claim set of a login whose ID token lives 60 seconds, the
// default of a Keycloak realm.
func shortToken() map[string]any { return map[string]any{"exp": time.Now().Add(time.Minute).Unix()} }

func TestSessionLivesTheConfiguredTTLNotTheIDToken(t *testing.T) {
	clock := time.Now()
	ttl := 10 * time.Minute
	e := startLoginWith(t, loginOpt{now: func() time.Time { return clock }, ttl: ttl, login: shortToken(), tenancy: []config.Tenancy{multiTenancy}})
	e.follow(t, e.base+"/collections")
	if code := e.pick(t, "beta"); code != http.StatusSeeOther {
		t.Fatalf("pick = %d", code)
	}
	start := clock
	for name, at := range map[string]time.Duration{"61s": 61 * time.Second, "ttl-1s": ttl - time.Second} {
		clock = start.Add(at)
		resp, _ := get(t, e.client, e.base+"/collections")
		if resp.StatusCode != http.StatusOK || e.svc.principal().TenantID != "beta" {
			t.Errorf("at %s: %d tenant %q, want 200 and the chosen tenant", name, resp.StatusCode, e.svc.principal().TenantID)
		}
	}
	clock = start.Add(ttl)
	resp, _ := get(t, e.client, e.base+"/collections")
	wantLoginRedirect(t, "at ttl", resp)
	if resp, _ := e.postRaw(t, "/_test/post", url.Values{"csrf": {e.csrf(t)}}); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("POST at ttl = %d, want 401", resp.StatusCode)
	}
}

func TestSessionAndChoiceCookiesEndAtTheTTL(t *testing.T) {
	ttl := time.Hour
	e := startLoginWith(t, loginOpt{ttl: ttl, login: shortToken(), tenancy: []config.Tenancy{multiTenancy}})
	before := time.Now()
	resp, _ := get(t, e.client, e.walkToCallback(t))
	var exp time.Time
	for _, c := range resp.Cookies() {
		if c.Name == "anyrag_session" {
			exp = c.Expires
		}
	}
	if exp.Before(before.Add(ttl-time.Second)) || exp.After(time.Now().Add(ttl+time.Second)) {
		t.Errorf("session cookie expires %s, want the ttl (%s) from now", exp, ttl)
	}
	e.follow(t, e.base+"/collections")
	resp, _ = e.postRaw(t, "/auth/tenant", url.Values{"csrf": {e.csrf(t)}, "tenant": {"beta"}})
	var choice time.Time
	for _, c := range resp.Cookies() {
		if c.Name == "anyrag_tenant" {
			choice = c.Expires
		}
	}
	if !choice.Equal(exp) {
		t.Errorf("tenant cookie expires %s, want the session's %s", choice, exp)
	}
}

func TestIDTokenIsStillVerifiedAtTheCallback(t *testing.T) {
	// An ID token that is already over at sign-in gives no session, whatever the TTL.
	e := startLoginWith(t, loginOpt{login: map[string]any{"exp": time.Now().Add(-time.Hour).Unix()}})
	resp, _ := get(t, e.client, e.walkToCallback(t))
	u, _ := url.Parse(e.base)
	for _, c := range e.client.Jar.Cookies(u) {
		if c.Name == "anyrag_session" {
			t.Errorf("expired ID token left a session cookie, status %d", resp.StatusCode)
		}
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("expired ID token = %d, want 400", resp.StatusCode)
	}
}

func TestNonPositiveSessionTTLTakesTheDefault(t *testing.T) {
	clock := time.Now()
	e := startLoginWith(t, loginOpt{now: func() time.Time { return clock }, ttl: -time.Minute})
	e.follow(t, e.base+"/collections")
	clock = clock.Add(7 * time.Hour)
	if resp, _ := get(t, e.client, e.base+"/collections"); resp.StatusCode != http.StatusOK {
		t.Errorf("at 7h = %d, want the 8h default", resp.StatusCode)
	}
	clock = clock.Add(2 * time.Hour)
	resp, _ := get(t, e.client, e.base+"/collections")
	wantLoginRedirect(t, "at 9h", resp)
}

// endedWith signs in, loads a page for the CSRF cookie and moves the clock
// past the session (ttl 5m); it returns the clock, which tests may move.
func endedWith(t *testing.T, o loginOpt, prep ...func(*loginEnv)) *loginEnv {
	t.Helper()
	clock := new(time.Time)
	*clock = time.Now()
	o.now = func() time.Time { return *clock }
	o.ttl = 5 * time.Minute
	o.login = map[string]any{"exp": clock.Add(48 * time.Hour).Unix()}
	e := startLoginWith(t, o)
	e.clock = clock
	e.follow(t, e.base+"/collections")
	for _, f := range prep {
		f(e)
	}
	*clock = clock.Add(time.Hour)
	return e
}

func multipartBody(csrf string) string {
	return "--XX\r\nContent-Disposition: form-data; name=\"csrf\"\r\n\r\n" + csrf + "\r\n" +
		"--XX\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.txt\"\r\nContent-Type: text/plain\r\n\r\nfile text\r\n--XX--\r\n"
}

func TestPostAfterSessionEndSaysSoAndKeepsNothing(t *testing.T) {
	const secret = "private-draft-text"
	for name, c := range map[string]struct {
		multipart bool
		hdr       []string
		want      []string
	}{
		"form":   {false, nil, []string{"Your sign-in ended", "Nothing was saved", `target="_blank"`, `href="/auth/login`, "choose the file again"}},
		"htmx":   {false, []string{"HX-Request", "true"}, []string{"Your sign-in ended", "Nothing was saved"}},
		"upload": {true, nil, []string{"Your sign-in ended", "Nothing was saved", "choose the file again"}},
	} {
		e := endedWith(t, loginOpt{})
		var req *http.Request
		if c.multipart {
			req, _ = http.NewRequest(http.MethodPost, e.base+"/_test/post", strings.NewReader(multipartBody(e.csrf(t))))
			req.Header.Set("Content-Type", "multipart/form-data; boundary=XX")
		} else {
			req, _ = http.NewRequest(http.MethodPost, e.base+"/_test/post", strings.NewReader(url.Values{"csrf": {e.csrf(t)}, "note": {secret}}.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for i := 0; i+1 < len(c.hdr); i += 2 {
			req.Header.Set(c.hdr[i], c.hdr[i+1])
		}
		resp, body := e.do(t, req)
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("Cache-Control") != "private, no-store" {
			t.Errorf("%s: %d Cache-Control %q, want 401 and private, no-store", name, resp.StatusCode, resp.Header.Get("Cache-Control"))
		}
		if strings.Contains(body, secret) || strings.Contains(body, "file text") || strings.Contains(body, "posted") {
			t.Errorf("%s: the page echoes the form or ran the handler: %s", name, body)
		}
		wantAll(t, body, c.want...)
		if got := resp.Header.Get("HX-Retarget") == "body" && resp.Header.Get("HX-Reswap") == "innerHTML"; got != (len(c.hdr) > 0) {
			t.Errorf("%s: htmx retarget = %v, headers %v", name, got, resp.Header)
		}
	}
}

func TestPostAfterSessionEndWithoutCSRFGetsThePlain401(t *testing.T) {
	e := endedWith(t, loginOpt{})
	csrf := e.csrf(t)
	for name, c := range map[string]struct {
		form url.Values
		hdr  []string
	}{
		"no token":    {url.Values{"note": {"x"}}, nil},
		"wrong token": {url.Values{"csrf": {"wrong"}, "note": {"x"}}, nil},
		"cross-site":  {url.Values{"csrf": {csrf}, "note": {"x"}}, []string{"Sec-Fetch-Site", "cross-site"}},
	} {
		resp, body := e.postRaw(t, "/_test/post", c.form, c.hdr...)
		if resp.StatusCode != http.StatusUnauthorized || strings.Contains(body, "sign-in ended") || !strings.Contains(body, "unauthenticated") {
			t.Errorf("%s: %d, want the plain 401: %s", name, resp.StatusCode, body)
		}
	}
}

func TestHTMXSwapsTheAuthErrorPages(t *testing.T) {
	e := startLoginWith(t, loginOpt{})
	_, page := e.follow(t, e.base+"/collections")
	wantAll(t, page, `"code":"401","swap":true`, `"code":"403","swap":true`)
}

func TestAuthRoutesKeepAPlainAnswerAfterSessionEnd(t *testing.T) {
	e := endedWith(t, loginOpt{})
	csrf := e.csrf(t)
	resp, body := e.postRaw(t, "/auth/tenant", url.Values{"csrf": {csrf}, "tenant": {"x"}, "next": {"/"}})
	if resp.StatusCode != http.StatusUnauthorized || strings.Contains(body, "sign-in ended") {
		t.Errorf("tenant after the session ended = %d: %s", resp.StatusCode, body)
	}
	resp, _ = e.postRaw(t, "/auth/logout", url.Values{"csrf": {csrf}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("logout after the session ended = %d, want 303", resp.StatusCode)
	}
}

func TestExpiredSessionNeverAuthenticatesWithKeptCookies(t *testing.T) {
	e := endedWith(t, loginOpt{tenancy: []config.Tenancy{multiTenancy}}, func(e *loginEnv) { e.pick(t, "beta") })
	before := e.svc.principal()
	resp, _ := get(t, e.client, e.base+"/collections")
	wantLoginRedirect(t, "GET page", resp)
	csrf := e.csrf(t)
	for name, path := range map[string]string{"page POST": "/_test/post", "tenant choice": "/auth/tenant"} {
		resp, _ := e.postRaw(t, path, url.Values{"csrf": {csrf}, "tenant": {"acme"}, "next": {"/"}})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s with an ended session = %d, want 401", name, resp.StatusCode)
		}
	}
	if got := e.svc.principal(); got.Subject != before.Subject || got.TenantID != before.TenantID {
		t.Errorf("a service call ran for an ended session: %+v", got)
	}
}

func TestHTMXErrorPagesRetargetTheBody(t *testing.T) {
	e := startLoginWith(t, loginOpt{})
	e.follow(t, e.base+"/collections")
	for _, hx := range []bool{true, false} {
		var hdr []string
		if hx {
			hdr = []string{"HX-Request", "true"}
		}
		resp, _ := e.postRaw(t, "/_test/post", url.Values{"csrf": {"wrong"}}, hdr...)
		got := resp.Header.Get("HX-Retarget") == "body" && resp.Header.Get("HX-Reswap") == "innerHTML"
		if resp.StatusCode != http.StatusForbidden || got != hx {
			t.Errorf("htmx=%v wrong CSRF: %d headers %v, want 403 and retarget=%v", hx, resp.StatusCode, resp.Header, hx)
		}
	}
}

func TestSeveralTenantsNoneChosenShowsTheChoiceOnGET(t *testing.T) {
	e := startLoginWith(t, loginOpt{tenancy: []config.Tenancy{multiTenancy}})
	resp, body := e.follow(t, e.base+"/collections")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET with no tenant chosen = %d: %s", resp.StatusCode, body)
	}
	wantAll(t, body, "Choose a tenant", `name="tenant" value="acme"`, `name="tenant" value="beta"`)
	if resp.Header.Get("HX-Retarget") != "" {
		t.Errorf("plain GET got HX-Retarget %q", resp.Header.Get("HX-Retarget"))
	}
	req, _ := http.NewRequest(http.MethodGet, e.base+"/collections", nil)
	req.Header.Set("HX-Request", "true")
	resp, _ = e.do(t, req)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("HX-Retarget") != "body" || resp.Header.Get("HX-Reswap") != "innerHTML" {
		t.Errorf("htmx GET = %d headers %v, want 200 retargeted to the body", resp.StatusCode, resp.Header)
	}
	// A POST gets no page: the plain 403, and the handler does not run.
	resp, body = e.postRaw(t, "/_test/post", url.Values{"csrf": {e.csrf(t)}})
	if resp.StatusCode != http.StatusForbidden || strings.Contains(body, "Your login is in several tenants") {
		t.Errorf("POST with no tenant chosen = %d: %s", resp.StatusCode, body)
	}
	if code := e.pick(t, "beta"); code != http.StatusSeeOther {
		t.Fatalf("pick = %d", code)
	}
	if resp, body := e.follow(t, e.base+"/collections"); resp.StatusCode != http.StatusOK || strings.Contains(body, "Your login is in several tenants") {
		t.Errorf("after choosing = %d: %s", resp.StatusCode, body)
	}
}
