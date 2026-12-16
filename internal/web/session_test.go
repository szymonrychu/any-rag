package web_test

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/config"
)

// hidden reads the hidden inputs of a page the way a browser does: entities
// decoded, so a CR or LF written as a numeric reference comes back as itself.
func hidden(body string) url.Values {
	out := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([^"]*)" value="([^"]*)">`).FindAllStringSubmatch(body, -1) {
		out.Add(html.UnescapeString(m[1]), html.UnescapeString(m[2]))
	}
	return out
}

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
	if exp.Before(before.Add(ttl+24*time.Hour-time.Second)) || exp.After(time.Now().Add(ttl+24*time.Hour+time.Second)) {
		t.Errorf("session cookie expires %s, want the ttl plus the 24 h the browser keeps it (%s) from now", exp, ttl)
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

const typed = "line one\r\nline <two> & \"three\" 'x'\n\ttab é世 [[x]]\r\n"

func TestPostAfterSessionEndKeepsTheText(t *testing.T) {
	e := endedWith(t, loginOpt{})
	csrf := e.csrf(t)
	resp, body := e.postRaw(t, "/_test/echo?x=1", url.Values{"csrf": {csrf}, "body_json": {typed}, "title": {"T"}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST after the session ended = %d, want 401: %s", resp.StatusCode, body)
	}
	wantAll(t, body, "Sign-in ended", "Nothing was saved", `target="_blank"`, `href="/auth/login`, `<form method="post" action="/_test/echo?x=1">`, "Send again", "&#13;&#10;")
	if strings.Contains(body, "\r") {
		t.Errorf("a raw CR is in the page: a browser would turn it into LF")
	}
	if strings.Contains(body, "<two>") || strings.Contains(body, `"three"`) {
		t.Errorf("posted text is not escaped in the raw body: %s", body)
	}
	if got := resp.Header.Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("Cache-Control = %q, want private, no-store", got)
	}
	form := hidden(body)
	if form.Get("body_json") != typed || form.Get("title") != "T" {
		t.Errorf("echoed fields %q, want body_json %q", form, typed)
	}
	if form.Get("csrf") != csrf || len(form["csrf"]) != 1 {
		t.Errorf("echoed csrf %q, want the request's %q once", form["csrf"], csrf)
	}
	// Sign in again (the new tab), then send the same fields to the same path.
	e.follow(t, e.base+"/collections")
	resp, got := e.postRaw(t, "/_test/echo?x=1", form)
	if resp.StatusCode != http.StatusOK || got != typed {
		t.Errorf("resend = %d %q, want 200 and the exact text %q", resp.StatusCode, got, typed)
	}
}

func TestPostAfterSessionEndWithoutCSRFShowsNoField(t *testing.T) {
	const secret = "private-draft-text"
	e := endedWith(t, loginOpt{})
	csrf := e.csrf(t)
	for name, c := range map[string]struct {
		form url.Values
		hdr  []string
	}{
		"no token":    {url.Values{"body_json": {secret}}, nil},
		"wrong token": {url.Values{"csrf": {"wrong"}, "body_json": {secret}}, nil},
		"cross-site":  {url.Values{"csrf": {csrf}, "body_json": {secret}}, []string{"Sec-Fetch-Site", "cross-site"}},
	} {
		resp, body := e.postRaw(t, "/_test/echo", c.form, c.hdr...)
		if resp.StatusCode != http.StatusUnauthorized || strings.Contains(body, secret) || strings.Contains(body, "Send again") || !strings.Contains(body, "unauthenticated") {
			t.Errorf("%s: %d, want the plain 401 with nothing echoed: %s", name, resp.StatusCode, body)
		}
	}
}

func TestPostAfterSessionEndHTMXCanShowTheMessage(t *testing.T) {
	e := endedWith(t, loginOpt{})
	resp, body := e.postRaw(t, "/_test/echo", url.Values{"csrf": {e.csrf(t)}, "body_json": {"x"}}, "HX-Request", "true")
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("HX-Retarget") != "body" || resp.Header.Get("HX-Reswap") != "innerHTML" || !strings.Contains(body, "Send again") {
		t.Errorf("htmx POST = %d %v: %s", resp.StatusCode, resp.Header, body)
	}
	// htmx swaps no 4xx answer unless told; the layout tells it for 401 and 403.
	_, page := e.follow(t, e.base+"/collections")
	wantAll(t, page, `"code":"401","swap":true`, `"code":"403","swap":true`)
}

func TestAuthRoutesKeepAPlainAnswerAfterSessionEnd(t *testing.T) {
	e := endedWith(t, loginOpt{})
	csrf := e.csrf(t)
	resp, body := e.postRaw(t, "/auth/tenant", url.Values{"csrf": {csrf}, "tenant": {"x"}, "next": {"/"}})
	if resp.StatusCode != http.StatusUnauthorized || strings.Contains(body, "Send again") {
		t.Errorf("tenant after the session ended = %d: %s", resp.StatusCode, body)
	}
	resp, _ = e.postRaw(t, "/auth/logout", url.Values{"csrf": {csrf}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("logout after the session ended = %d, want 303", resp.StatusCode)
	}
}

func TestPostAfterSessionEndMultipartKeepsNoFile(t *testing.T) {
	e := endedWith(t, loginOpt{})
	var b strings.Builder
	b.WriteString("--XX\r\nContent-Disposition: form-data; name=\"csrf\"\r\n\r\n" + e.csrf(t) + "\r\n")
	b.WriteString("--XX\r\nContent-Disposition: form-data; name=\"note\"\r\n\r\nprivate\r\n")
	b.WriteString("--XX\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.txt\"\r\nContent-Type: text/plain\r\n\r\nfile text\r\n--XX--\r\n")
	req, _ := http.NewRequest(http.MethodPost, e.base+"/_test/post", strings.NewReader(b.String()))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=XX")
	resp, body := e.do(t, req)
	if resp.StatusCode != http.StatusUnauthorized || strings.Contains(body, "private") || strings.Contains(body, "file text") || !strings.Contains(body, "choose the file again") || strings.Contains(body, "Send again") {
		t.Errorf("multipart after the session ended = %d: %s", resp.StatusCode, body)
	}
}

// typedForm posts the typed text to the echo path and returns the form the ended page offers.
func typedForm(t *testing.T, e *loginEnv) url.Values {
	t.Helper()
	resp, body := e.postRaw(t, "/_test/echo", url.Values{"csrf": {e.csrf(t)}, "body_json": {typed}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("typed POST = %d: %s", resp.StatusCode, body)
	}
	f := hidden(body)
	if f.Get("_resend") == "" || f.Get("body_json") != typed {
		t.Fatalf("form %q lacks the resend field or the text", f)
	}
	return f
}

// wantKept checks a refusal that keeps the text: 403, the text is on the page,
// and Send again is offered only with offered.
func wantKept(t *testing.T, name string, resp *http.Response, body string, offered bool, parts ...string) {
	t.Helper()
	if resp.StatusCode != http.StatusForbidden || body == typed {
		t.Errorf("%s: %d, want 403 and no save", name, resp.StatusCode)
	}
	if resp.Header.Get("Cache-Control") != "private, no-store" {
		t.Errorf("%s: Cache-Control %q", name, resp.Header.Get("Cache-Control"))
	}
	wantAll(t, body, append([]string{"Nothing was saved", "line &lt;two&gt;"}, parts...)...)
	if has := strings.Contains(body, "Send again</button>"); has != offered {
		t.Errorf("%s: Send again offered = %v, want %v", name, has, offered)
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

func TestResendRefusedForAnotherLogin(t *testing.T) {
	e := endedWith(t, loginOpt{})
	form := typedForm(t, e)
	e.issuer.SetLogin(map[string]any{"sub": "bob", "groups": []string{"eng"}, "exp": time.Now().Add(48 * time.Hour).Unix()})
	e.follow(t, e.base+"/collections")
	resp, body := e.postRaw(t, "/_test/echo", form)
	wantKept(t, "other login", resp, body, true, "different login", "alice")
}

func TestResendTenantMustMatch(t *testing.T) {
	e := endedWith(t, loginOpt{tenancy: []config.Tenancy{multiTenancy}}, func(e *loginEnv) {
		if code := e.pick(t, "beta"); code != http.StatusSeeOther {
			t.Fatalf("pick = %d", code)
		}
	})
	form := typedForm(t, e)
	e.follow(t, e.base+"/collections") // a new sign-in: the tenant choice starts empty
	if code := e.pick(t, "acme"); code != http.StatusSeeOther {
		t.Fatalf("pick acme = %d", code)
	}
	resp, body := e.postRaw(t, "/_test/echo", form)
	wantKept(t, "other tenant", resp, body, true, "different tenant", "beta")
	if code := e.pick(t, "beta"); code != http.StatusSeeOther {
		t.Fatalf("pick beta = %d", code)
	}
	if resp, got := e.postRaw(t, "/_test/echo", form); resp.StatusCode != http.StatusOK || got != typed {
		t.Errorf("same login and tenant = %d %q, want the exact text", resp.StatusCode, got)
	}
}

func TestResendFieldTamperedOrForeignIsRefused(t *testing.T) {
	e := endedWith(t, loginOpt{})
	form := typedForm(t, e)
	e.follow(t, e.base+"/collections")
	if resp, got := e.postRaw(t, "/_test/echo", form); resp.StatusCode != http.StatusOK || got != typed {
		t.Fatalf("intact resend = %d %q", resp.StatusCode, got)
	}
	b := []byte(form.Get("_resend"))
	b[len(b)/2] ^= 1
	bad := url.Values{"csrf": form["csrf"], "body_json": form["body_json"], "_resend": {string(b)}}
	resp, body := e.postRaw(t, "/_test/echo", bad)
	wantKept(t, "tampered", resp, body, false, "could not be tied", "<textarea readonly")
	resp, body = e.postRaw(t, "/_test/post", form) // made for another path
	wantKept(t, "other path", resp, body, false, "could not be tied")
	resp, body = e.postRaw(t, "/_test/echo", url.Values{"csrf": form["csrf"], "body_json": form["body_json"], "_resend": {"x"}})
	wantKept(t, "garbage", resp, body, false, "could not be tied")
}

func TestResendFieldNeverReachesTheHandler(t *testing.T) {
	e := endedWith(t, loginOpt{})
	resp, body := e.postRaw(t, "/_test/seen", url.Values{"csrf": {e.csrf(t)}, "body_json": {typed}})
	form := hidden(body)
	if resp.StatusCode != http.StatusUnauthorized || form.Get("_resend") == "" {
		t.Fatalf("setup: %d %s", resp.StatusCode, body)
	}
	e.follow(t, e.base+"/collections")
	if resp, got := e.postRaw(t, "/_test/seen", form); resp.StatusCode != http.StatusOK || got != "seen:" {
		t.Errorf("handler saw the resend field: %d %q", resp.StatusCode, got)
	}
}

func TestEndedPageWithoutReadableCookieShowsTextReadOnly(t *testing.T) {
	e := endedWith(t, loginOpt{})
	csrf := e.csrf(t)
	u, _ := url.Parse(e.base)
	e.client.Jar.SetCookies(u, []*http.Cookie{{Name: "anyrag_session", Value: "not-a-session", Path: "/"}})
	resp, body := e.postRaw(t, "/_test/echo", url.Values{"csrf": {csrf}, "body_json": {typed}})
	if resp.StatusCode != http.StatusUnauthorized || strings.Contains(body, "Send again</button>") || strings.Contains(body, `name="_resend"`) {
		t.Fatalf("unreadable cookie = %d, want 401 with no Send again: %s", resp.StatusCode, body)
	}
	wantAll(t, body, "Nothing was saved", "<textarea readonly", "line &lt;two&gt;")
	if resp.Header.Get("Cache-Control") != "private, no-store" {
		t.Errorf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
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

func TestEndedFormWithNoTenantChosenGetsNoResendToken(t *testing.T) {
	e := endedWith(t, loginOpt{tenancy: []config.Tenancy{multiTenancy}}, func(e *loginEnv) {
		if code := e.pick(t, "beta"); code != http.StatusSeeOther {
			t.Fatalf("pick = %d", code)
		}
	})
	// The cookies are those of a session that chose a tenant: a token is offered.
	typedForm(t, e)
	// A session that ended before any tenant was chosen: the text is read-only.
	e2 := endedWith(t, loginOpt{tenancy: []config.Tenancy{multiTenancy}})
	resp, body := e2.postRaw(t, "/_test/echo", url.Values{"csrf": {e2.csrf(t)}, "body_json": {typed}})
	if resp.StatusCode != http.StatusUnauthorized || strings.Contains(body, "Send again</button>") || hidden(body).Get("_resend") != "" {
		t.Errorf("no tenant chosen: %d, want the text read-only without a resend token: %s", resp.StatusCode, body)
	}
	wantAll(t, body, "<textarea readonly", "line &lt;two&gt;")
}

func TestResendThatMeetsAnEndedSessionKeepsItsOriginalLogin(t *testing.T) {
	e := endedWith(t, loginOpt{})
	form := typedForm(t, e) // typed as alice
	e.issuer.SetLogin(map[string]any{"sub": "bob", "groups": []string{"eng"}, "exp": time.Now().Add(48 * time.Hour).Unix()})
	e.follow(t, e.base+"/collections") // the browser now holds bob's cookies
	*e.clock = e.clock.Add(time.Hour)  // and that session ended too

	resp, body := e.postRaw(t, "/_test/echo", form)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "alice") || strings.Contains(body, "bob") {
		t.Fatalf("resend into a second ended session = %d, want 401 naming alice only: %s", resp.StatusCode, body)
	}
	again := hidden(body)
	if again.Get("_resend") == "" || again.Get("body_json") != typed {
		t.Fatalf("form %q lacks the resend field or the text", again)
	}
	// The new token still opens to alice: signed in as bob it is refused, as alice it saves.
	e.follow(t, e.base+"/collections")
	resp, body = e.postRaw(t, "/_test/echo", again)
	wantKept(t, "token of alice under bob", resp, body, true, "different login", "alice")
	*e.clock = e.clock.Add(time.Hour)
	e.issuer.SetLogin(map[string]any{"sub": "alice", "groups": []string{"eng"}, "exp": time.Now().Add(48 * time.Hour).Unix()})
	e.follow(t, e.base+"/collections")
	if resp, got := e.postRaw(t, "/_test/echo", again); resp.StatusCode != http.StatusOK || got != typed {
		t.Errorf("resend as alice = %d %q, want the exact text", resp.StatusCode, got)
	}
}

func TestResendThatMeetsAnEndedSessionKeepsItsOriginalTenant(t *testing.T) {
	e := endedWith(t, loginOpt{tenancy: []config.Tenancy{multiTenancy}}, func(e *loginEnv) {
		if code := e.pick(t, "beta"); code != http.StatusSeeOther {
			t.Fatalf("pick = %d", code)
		}
	})
	form := typedForm(t, e) // typed in beta
	e.follow(t, e.base+"/collections")
	if code := e.pick(t, "acme"); code != http.StatusSeeOther {
		t.Fatalf("pick acme = %d", code)
	}
	*e.clock = e.clock.Add(time.Hour) // the acme session ended

	resp, body := e.postRaw(t, "/_test/echo", form)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resend into a second ended session = %d, want 401: %s", resp.StatusCode, body)
	}
	again := hidden(body)
	e.follow(t, e.base+"/collections")
	if code := e.pick(t, "acme"); code != http.StatusSeeOther {
		t.Fatalf("pick acme = %d", code)
	}
	resp, body = e.postRaw(t, "/_test/echo", again)
	wantKept(t, "token of beta under acme", resp, body, true, "different tenant", "beta")
	if code := e.pick(t, "beta"); code != http.StatusSeeOther {
		t.Fatalf("pick beta = %d", code)
	}
	if resp, got := e.postRaw(t, "/_test/echo", again); resp.StatusCode != http.StatusOK || got != typed {
		t.Errorf("resend in beta = %d %q, want the exact text", resp.StatusCode, got)
	}
}

func TestResendWithBrokenTokenMeetingAnEndedSessionShowsTextReadOnly(t *testing.T) {
	e := endedWith(t, loginOpt{})
	form := typedForm(t, e)
	garbage := url.Values{"csrf": form["csrf"], "body_json": form["body_json"], "_resend": {"x"}}
	for name, c := range map[string]struct {
		path string
		form url.Values
	}{"garbage": {"/_test/echo", garbage}, "wrong path": {"/_test/post", form}} {
		resp, body := e.postRaw(t, c.path, c.form)
		if resp.StatusCode != http.StatusUnauthorized || strings.Contains(body, `name="_resend"`) || strings.Contains(body, "Send again</button>") {
			t.Errorf("%s: %d, want 401 read-only: %s", name, resp.StatusCode, body)
		}
		wantAll(t, body, "could not be tied", "Nothing was saved", "<textarea readonly", "line &lt;two&gt;")
	}
}
