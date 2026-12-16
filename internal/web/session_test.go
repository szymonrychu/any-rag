package web_test

import (
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/metrics"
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

func TestIDTokenIsStillVerifiedAtTheCallback(t *testing.T) {
	// An ID token that is already over at sign-in gives no session.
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

func TestSessionOutlivesSeveralAccessTokensWhenUsed(t *testing.T) {
	clock := time.Now()
	e := startLoginWith(t, loginOpt{now: func() time.Time { return clock }, access: time.Minute, idle: time.Hour})
	e.login(t)
	for i := range 6 {
		clock = clock.Add(45 * time.Second)
		if resp, _ := get(t, e.client, e.base+"/collections"); resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d = %d, want 200", i, resp.StatusCode)
		}
	}
	if e.issuer.Refreshes() < 5 {
		t.Errorf("%d refreshes, want one per request past the lead", e.issuer.Refreshes())
	}
}

func TestUnusedSessionEndsWhenTheIssuerSaysSo(t *testing.T) {
	clock := time.Now()
	e := startLoginWith(t, loginOpt{now: func() time.Time { return clock }, access: time.Minute, idle: 10 * time.Minute})
	e.login(t)
	clock = clock.Add(11 * time.Minute) // nobody used it for longer than the issuer keeps it
	resp, _ := get(t, e.client, e.base+"/collections")
	wantLoginRedirect(t, "idle past the issuer's limit", resp)
}

func TestGroupRemovedAtTheIssuerStopsWorkingAtTheNextRefresh(t *testing.T) {
	clock := time.Now()
	e := startLoginWith(t, loginOpt{now: func() time.Time { return clock }, access: time.Minute, tenancy: []config.Tenancy{{DefaultTenant: "default", Tenants: []config.TenantConfig{{Name: "acme", Groups: []string{"eng"}}}}}})
	e.login(t)
	e.issuer.SetLogin(map[string]any{"sub": "alice", "groups": []string{"other"}})
	clock = clock.Add(2 * time.Minute)
	if resp, _ := get(t, e.client, e.base+"/collections"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("after the group was removed = %d, want 403", resp.StatusCode)
	}
}

func TestClaimsTheMappingRefusesEndTheSessionAtARefresh(t *testing.T) {
	clock := time.Now()
	e := startLoginWith(t, loginOpt{now: func() time.Time { return clock }, access: time.Minute})
	e.login(t)
	e.failMap.Store(true)
	clock = clock.Add(2 * time.Minute)
	resp, _ := get(t, e.client, e.base+"/collections")
	wantLoginRedirect(t, "mapping refuses", resp)
	e.failMap.Store(false)
	resp, _ = get(t, e.client, e.base+"/collections")
	wantLoginRedirect(t, "the ended session stays ended", resp)
}

// unreachable signs in, then makes the issuer down and moves the clock past the
// identity and its skew: the session is kept but cannot be renewed.
func unreachable(t *testing.T) (*loginEnv, *time.Time) {
	t.Helper()
	clock := new(time.Time)
	*clock = time.Now()
	e := startLoginWith(t, loginOpt{now: func() time.Time { return *clock }, access: time.Minute})
	e.clock = clock
	e.follow(t, e.base+"/collections")
	e.issuer.SetDown(true)
	*clock = clock.Add(2 * time.Minute)
	return e, clock
}

func TestIssuerDownPastTheIdentityIs503WithARetryAndTheSignInIsKept(t *testing.T) {
	e, clock := unreachable(t)
	resp, body := get(t, e.client, e.base+"/collections")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "5" {
		t.Fatalf("GET = %d Retry-After %q: %s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	wantAll(t, body, "cannot be reached", "your sign-in is kept")
	hx, _ := get(t, e.client, e.base+"/collections", "HX-Request", "true")
	if hx.StatusCode != http.StatusServiceUnavailable || hx.Header.Get("HX-Retarget") != "body" || hx.Header.Get("HX-Reswap") != "innerHTML" {
		t.Errorf("htmx GET = %d %v", hx.StatusCode, hx.Header)
	}
	e.issuer.SetDown(false)
	*clock = clock.Add(6 * time.Second)
	if resp, _ := get(t, e.client, e.base+"/collections"); resp.StatusCode != http.StatusOK {
		t.Errorf("after the issuer is back = %d, want 200 without a new sign-in", resp.StatusCode)
	}
}

// countingBody is a large upload body that counts what the server takes from it.
type countingBody struct {
	read, size int64
	mu         sync.Mutex
}

func (c *countingBody) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.read >= c.size {
		return 0, io.EOF
	}
	n := int64(len(p))
	if n > c.size-c.read {
		n = c.size - c.read
	}
	clear(p[:n])
	c.read += n
	return int(n), nil
}

func (c *countingBody) count() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.read
}

// uploadWithoutSession posts a 64 MiB multipart body to the real upload route
// and returns the answer and how much of the body the client got to send.
func uploadWithoutSession(t *testing.T, e *loginEnv) (*http.Response, string, int64) {
	t.Helper()
	const size = 64 << 20
	body := &countingBody{size: size}
	req, _ := http.NewRequest(http.MethodPost, e.base+"/collections/docs/upload", body)
	req.ContentLength = size
	req.Header.Set("Content-Type", "multipart/form-data; boundary=XX")
	resp, text := e.do(t, req)
	return resp, text, body.count()
}

func TestUploadWhileTheIssuerIsDownGets503AndTheBodyIsNotRead(t *testing.T) {
	e, _ := unreachable(t)
	resp, body, sent := uploadWithoutSession(t, e)
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "5" || resp.Header.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("POST = %d Retry-After %q Cache-Control %q: %s", resp.StatusCode, resp.Header.Get("Retry-After"), resp.Header.Get("Cache-Control"), body)
	}
	if resp.Header.Get("WWW-Authenticate") != "" {
		t.Errorf("a 503 carries the challenge %q", resp.Header.Get("WWW-Authenticate"))
	}
	wantAll(t, body, "Nothing was saved", "your sign-in is kept", "choose the file again")
	if strings.Contains(body, "Sign in in a new tab") {
		t.Errorf("a kept sign-in is told to sign in again: %s", body)
	}
	if sent > 4<<20 {
		t.Errorf("the client sent %d of %d bytes: the server read the body of an unauthenticated upload", sent, 64<<20)
	}
	hx, _ := e.postRaw(t, "/_test/post", url.Values{"csrf": {"x"}}, "HX-Request", "true")
	if hx.StatusCode != http.StatusServiceUnavailable || hx.Header.Get("HX-Retarget") != "body" {
		t.Errorf("htmx POST = %d %v", hx.StatusCode, hx.Header)
	}
}

func TestUploadAfterTheSessionEndedGets401WithAChallengeAndTheBodyIsNotRead(t *testing.T) {
	e := endedWith(t, loginOpt{})
	resp, body, sent := uploadWithoutSession(t, e)
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("POST = %d Cache-Control %q: %s", resp.StatusCode, resp.Header.Get("Cache-Control"), body)
	}
	if got := resp.Header.Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer ") || strings.Contains(got, "invalid_token") {
		t.Errorf("WWW-Authenticate %q, want a plain Bearer challenge", got)
	}
	wantAll(t, body, "Nothing was saved", "choose the file again")
	if sent > 4<<20 {
		t.Errorf("the client sent %d of %d bytes: the server read the body of an unauthenticated upload", sent, 64<<20)
	}
}

func TestLayoutLetsHTMXSwapA503(t *testing.T) {
	e := startLogin(t, nil)
	_, home := e.follow(t, e.base+"/collections")
	m := regexp.MustCompile(`<meta name="htmx-config" content='([^']*)'`).FindStringSubmatch(home)
	if m == nil {
		t.Fatalf("no htmx config in the page: %s", home[:min(len(home), 800)])
	}
	var cfg struct {
		ResponseHandling []struct {
			Code string `json:"code"`
			Swap bool   `json:"swap"`
		} `json:"responseHandling"`
	}
	if err := json.Unmarshal([]byte(html.UnescapeString(m[1])), &cfg); err != nil {
		t.Fatal(err)
	}
	for _, r := range cfg.ResponseHandling {
		if r.Code == "503" {
			if !r.Swap {
				t.Error("the 503 rule does not swap")
			}
			return
		}
	}
	t.Errorf("no responseHandling rule for 503: %+v", cfg.ResponseHandling)
}

func TestEndedSessionOnHTMXReturnsToThePageThePersonWasOn(t *testing.T) {
	e := endedWith(t, loginOpt{})
	host := strings.TrimPrefix(e.base, "http://")
	for name, c := range map[string]struct{ current, want string }{
		"this site":    {"http://" + host + "/search?q=a#x", "/auth/login?next=%2Fsearch%3Fq%3Da"},
		"another site": {"http://evil.example.com/other", "/auth/login?next=%2Fjobs%3Ffrag%3D1"},
		"no header":    {"", "/auth/login?next=%2Fjobs%3Ffrag%3D1"},
		"not a url":    {"::", "/auth/login?next=%2Fjobs%3Ffrag%3D1"},
	} {
		hdr := []string{"HX-Request", "true"}
		if c.current != "" {
			hdr = append(hdr, "HX-Current-URL", c.current)
		}
		resp, _ := get(t, e.client, e.base+"/jobs?frag=1", hdr...)
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("HX-Redirect") != c.want {
			t.Errorf("%s: %d HX-Redirect %q, want %q", name, resp.StatusCode, resp.Header.Get("HX-Redirect"), c.want)
		}
	}
}

func TestChoosePageOfAnHTMXRequestReturnsToThePageThePersonWasOn(t *testing.T) {
	e := startLoginWith(t, loginOpt{tenancy: []config.Tenancy{multiTenancy}})
	e.follow(t, e.base+"/collections")
	host := strings.TrimPrefix(e.base, "http://")
	_, body := get(t, e.client, e.base+"/jobs?frag=1", "HX-Request", "true", "HX-Current-URL", "http://"+host+"/search?q=a")
	wantAll(t, body, `name="next" value="/search?q=a"`)
}

func TestTenantChoiceIsKeptForTheSamePersonAndIgnoredForAnother(t *testing.T) {
	e := endedWith(t, loginOpt{tenancy: []config.Tenancy{multiTenancy}}, func(e *loginEnv) {
		if code := e.pick(t, "beta"); code != http.StatusSeeOther {
			t.Fatalf("pick = %d", code)
		}
	})
	e.follow(t, e.base+"/collections") // the same person signs in again
	if resp, _ := get(t, e.client, e.base+"/collections"); resp.StatusCode != http.StatusOK || e.svc.principal().TenantID != "beta" {
		t.Errorf("same person: %d tenant %q, want the chosen beta", resp.StatusCode, e.svc.principal().TenantID)
	}
	e.issuer.SetLogin(map[string]any{"sub": "bob", "groups": []string{"eng"}})
	e.follow(t, e.base+"/auth/login")
	resp, body := get(t, e.client, e.base+"/collections")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Your login is in several tenants") {
		t.Errorf("another person: %d, want the tenant choice: %s", resp.StatusCode, body)
	}
}

func TestLogoutOfAnEndedSessionStillGoesToTheIssuer(t *testing.T) {
	e := endedWith(t, loginOpt{})
	get(t, e.client, e.base+"/collections") // the refresh finds the login ended
	resp, body := e.postRaw(t, "/auth/logout", url.Values{"csrf": {e.csrf(t)}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, e.issuer.URL+"/logout?client_id="+testClientID) || strings.Contains(body, "id_token_hint") {
		t.Errorf("logout = %d: %s", resp.StatusCode, body)
	}
}

func TestSessionCookieIsAHandleNotTheIdentity(t *testing.T) {
	groups := make([]string, 400)
	for i := range groups {
		groups[i] = "group-number-" + strings.Repeat("x", 8)
	}
	e := startLoginWith(t, loginOpt{login: map[string]any{"groups": groups}})
	if resp, _ := e.follow(t, e.base+"/collections"); resp.StatusCode != http.StatusOK || len(e.svc.principal().Groups) != 400 {
		t.Fatalf("400 groups = %d, %d groups seen", resp.StatusCode, len(e.svc.principal().Groups))
	}
	if n := len(e.sessionCookie(t).Value); n > 100 {
		t.Errorf("session cookie is %d bytes: it should be a handle", n)
	}
}

// endedWith signs in, loads a page for the CSRF cookie, ends the session at the
// issuer and moves the clock past the access token; it returns the env, whose
// clock tests may move.
func endedWith(t *testing.T, o loginOpt, prep ...func(*loginEnv)) *loginEnv {
	t.Helper()
	clock := new(time.Time)
	*clock = time.Now()
	o.now = func() time.Time { return *clock }
	e := startLoginWith(t, o)
	e.clock = clock
	e.follow(t, e.base+"/collections")
	for _, f := range prep {
		f(e)
	}
	e.issuer.EndSessions()
	*clock = clock.Add(2 * time.Hour)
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

// The ended page echoes nothing, so it is answered without reading the body
// or checking the CSRF token: a request with no valid token gets the same page.
func TestPostAfterSessionEndWithoutCSRFGetsTheSamePage(t *testing.T) {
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
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "Your sign-in ended") || strings.Contains(body, "posted") {
			t.Errorf("%s: %d, want the sign-in ended page: %s", name, resp.StatusCode, body)
		}
	}
}

func TestAuthRoutesKeepAPlainAnswerAfterSessionEnd(t *testing.T) {
	e := endedWith(t, loginOpt{})
	csrf := e.csrf(t)
	resp, body := e.postRaw(t, "/auth/tenant", url.Values{"csrf": {csrf}, "tenant": {"x"}, "next": {"/"}})
	if resp.StatusCode != http.StatusUnauthorized || strings.Contains(body, "sign-in ended") {
		t.Errorf("tenant after the session ended = %d: %s", resp.StatusCode, body)
	}
	resp, body = e.postRaw(t, "/auth/logout", url.Values{"csrf": {csrf}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "/logout?client_id=") {
		t.Errorf("logout after the session ended = %d, want the page that goes to the issuer: %s", resp.StatusCode, body)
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

func TestPagesBehindTheSessionAreCountedUnderTheirOwnRoute(t *testing.T) {
	e := startLoginWith(t, loginOpt{metrics: metrics.New("test", "test")})
	e.login(t)
	if resp, _ := get(t, e.client, e.base+"/collections"); resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /collections = %d", resp.StatusCode)
	}
	_, body := get(t, e.client, e.base+"/metrics")
	if !strings.Contains(body, `code="2xx",method="GET",route="GET /collections"} 2`) {
		t.Errorf("no request counted under GET /collections:\n%s", body)
	}
	if strings.Contains(body, `route="/"`) || strings.Contains(body, `route="unmatched"`) {
		t.Errorf("a page was counted under the root or unmatched route:\n%s", body)
	}
}
