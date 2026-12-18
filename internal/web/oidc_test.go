package web_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/auth"
	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/metrics"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store/sqlite"
	"github.com/szymonrychu/any-rag/internal/web"
)

const testClientID = "any-rag-ui"

var testKey = strings.Repeat("s", 32)

// principalService records the principal of the last ListCollections call.
type principalService struct {
	fakeService
	mu  sync.Mutex
	got rag.Principal
}

func (s *principalService) ListCollections(_ context.Context, p rag.Principal) ([]rag.Collection, error) {
	s.mu.Lock()
	s.got = p
	s.mu.Unlock()
	return []rag.Collection{{Name: "docs"}}, nil
}

func (s *principalService) principal() rag.Principal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got
}

type loginEnv struct {
	base    string
	client  *http.Client
	issuer  *authtest.Issuer
	svc     *principalService
	clock   *time.Time  // the UI clock of endedWith, which tests move
	failMap atomic.Bool // the mapping of claims refuses, like an unreadable tenant claim
}

// loginOpt tunes startLoginWith.
type loginOpt struct {
	now     func() time.Time // the clock of the UI, time.Now when nil
	access  time.Duration    // the issuer's token lifetime; an hour when zero
	idle    time.Duration    // how long the issuer keeps a login unused; for ever when zero
	tenancy []config.Tenancy // tenancy.* (the default tenant only when empty)
	login   map[string]any   // extra claims of the login ID token
	metrics *metrics.Metrics // counts the requests of the handler when set
}

// startLogin mounts the UI with OIDC login against an in-test issuer; the
// client plays the browser (cookie jar, no automatic redirects). tenancy
// defaults to the default tenant only.
func startLogin(t *testing.T, now func() time.Time, tenancy ...config.Tenancy) *loginEnv {
	t.Helper()
	return startLoginWith(t, loginOpt{now: now, tenancy: tenancy})
}

func startLoginWith(t *testing.T, o loginOpt) *loginEnv {
	t.Helper()
	iss := authtest.New(t)
	if o.now != nil {
		iss.SetClock(o.now)
	}
	iss.SetRotation(true)
	if o.access > 0 {
		iss.SetLifetimes(o.access, o.idle)
	} else if o.idle > 0 {
		iss.SetLifetimes(time.Hour, o.idle)
	}
	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	claims := map[string]any{"sub": "alice", "groups": []string{"eng"}}
	for k, v := range o.login {
		claims[k] = v
	}
	iss.SetLogin(claims)
	ctx := context.Background()
	tenancy := append(o.tenancy, config.Tenancy{DefaultTenant: "default"})
	v, err := auth.New(ctx, config.Auth{OIDC: config.OIDC{Issuer: iss.URL, Audience: authtest.Audience}, Claims: config.Claims{Groups: "groups"}},
		tenancy[0], func(p rag.Principal) rag.Principal { return p })
	if err != nil {
		t.Fatal(err)
	}
	svc := &principalService{}
	env := &loginEnv{issuer: iss, svc: svc}
	ts := httptest.NewUnstartedServer(nil)
	cfg := web.OIDCConfig{
		Issuer: iss.URL, ClientID: testClientID, RedirectURL: "http://" + ts.Listener.Addr().String() + "/auth/callback",
		SessionKey: testKey, SigningAlgs: auth.SigningAlgs, Select: v.Select, Tenants: v.Tenants, Resolve: func(p rag.Principal) rag.Principal { return p }, Now: o.now,
		Sessions: st.Sessions(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Map: func(claims map[string]any, subject string) (rag.Principal, error) {
			if env.failMap.Load() {
				return rag.Principal{}, errors.New("claims refused")
			}
			return v.MapClaims(claims, subject)
		},
	}
	login, err := web.NewOIDC(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ui := web.NewWithPostPage(web.Options{Service: svc, Auth: v.Authenticate, OIDC: login, Resource: api.NewProtectedResource("https://rag.example.com", iss.URL)})
	ts.Config.Handler = api.New(api.Options{UI: ui, Metrics: o.metrics}).Handler()
	ts.Start()
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	env.base = ts.URL
	env.client = &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return env
}

// follow walks redirects until a non-redirect response, like a browser.
func (e *loginEnv) follow(t *testing.T, u string) (*http.Response, string) {
	t.Helper()
	for range 10 {
		resp, body := get(t, e.client, u)
		if resp.StatusCode < 300 || resp.StatusCode > 399 {
			return resp, body
		}
		next, err := resp.Request.URL.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		u = next.String()
	}
	t.Fatal("too many redirects")
	return nil, ""
}

func (e *loginEnv) login(t *testing.T) {
	t.Helper()
	resp, body := e.follow(t, e.base+"/collections")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "alice") {
		t.Fatalf("login round trip = %d: %s", resp.StatusCode, body)
	}
}

func (e *loginEnv) sessionCookie(t *testing.T) *http.Cookie { return e.cookie(t, "anyrag_session") }

func (e *loginEnv) cookie(t *testing.T, name string) *http.Cookie {
	t.Helper()
	u, _ := url.Parse(e.base)
	for _, c := range e.client.Jar.Cookies(u) {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no %s cookie", name)
	return nil
}

func (e *loginEnv) setCookie(value string) {
	u, _ := url.Parse(e.base)
	e.client.Jar.SetCookies(u, []*http.Cookie{{Name: "anyrag_tenant", Value: value, Path: "/"}})
}

func TestLoginRoundTripGivesThePrincipalFromTheSession(t *testing.T) {
	e := startLogin(t, nil)
	e.login(t)
	if p := e.svc.principal(); p.Subject != "alice" || p.TenantID != "default" || len(p.Groups) != 1 || p.Groups[0] != "eng" {
		t.Errorf("principal = %+v", p)
	}
	// The session carries the next request: no second trip to the issuer.
	if resp, _ := get(t, e.client, e.base+"/collections"); resp.StatusCode != http.StatusOK {
		t.Errorf("second request = %d, want 200", resp.StatusCode)
	}
}

func TestSessionTenantComesFromGroupsAndTheSelectionHeader(t *testing.T) {
	e := startLogin(t, nil, config.Tenancy{DefaultTenant: "default", Tenants: []config.TenantConfig{
		{Name: "acme", Groups: []string{"eng"}}, {Name: "beta", Groups: []string{"ops"}},
	}})
	e.login(t)
	if p := e.svc.principal(); p.TenantID != "acme" {
		t.Errorf("principal = %+v, want tenant acme", p)
	}
	for header, want := range map[string]int{"acme": http.StatusOK, "beta": http.StatusForbidden} {
		req, _ := http.NewRequest("GET", e.base+"/collections", nil)
		req.Header.Set(rag.TenantHeader, header)
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s = %d, want %d", header, resp.StatusCode, want)
		}
	}
}

func TestUnauthenticatedBrowserIsRedirectedToLogin(t *testing.T) {
	e := startLogin(t, nil)
	cases := map[string]string{
		"/collections":       "/auth/login?next=%2Fcollections",
		"/search?q=a+b":      "/auth/login?next=%2Fsearch%3Fq%3Da%2Bb",
		"/documents/docs/a":  "/auth/login?next=%2Fdocuments%2Fdocs%2Fa",
		"/jobs/j1?x=1&y=%2F": "/auth/login?next=%2Fjobs%2Fj1%3Fx%3D1%26y%3D%252F",
	}
	for path, want := range cases {
		resp, _ := get(t, e.client, e.base+path)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != want {
			t.Errorf("GET %s = %d Location %q, want 303 %q", path, resp.StatusCode, resp.Header.Get("Location"), want)
		}
	}
}

func TestTamperedOrForeignSessionCookieIsRejected(t *testing.T) {
	e := startLogin(t, nil)
	e.login(t)
	good := e.sessionCookie(t)
	flip := func(v string) string {
		b := []byte(v)
		i := len(b) / 2
		if b[i] == 'A' {
			b[i] = 'B'
		} else {
			b[i] = 'A'
		}
		return string(b)
	}
	cases := map[string]string{
		"flipped byte": flip(good.Value),
		"truncated":    good.Value[:len(good.Value)/2],
		"garbage":      "not-a-session",
	}
	for name, v := range cases {
		jar, _ := cookiejar.New(nil)
		u, _ := url.Parse(e.base)
		jar.SetCookies(u, []*http.Cookie{{Name: "anyrag_session", Value: v, Path: "/"}})
		c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, _ := get(t, c, e.base+"/collections")
		if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/auth/login") {
			t.Errorf("%s: GET /collections = %d Location %q, want redirect to login", name, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}

func TestSessionEndedByTheIssuerLogsInAgain(t *testing.T) {
	clock := time.Now()
	e := startLogin(t, func() time.Time { return clock })
	e.login(t)
	e.issuer.EndSessions()
	clock = clock.Add(2 * time.Hour) // the token is old: the refresh finds the session ended
	resp, _ := get(t, e.client, e.base+"/collections")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/auth/login?next=%2Fcollections" {
		t.Errorf("ended session = %d Location %q, want redirect to login", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestCallbackRejectsWrongStateAndMissingLogin(t *testing.T) {
	e := startLogin(t, nil)
	// Start a login so the pending cookie exists, then replay the callback with another state.
	resp, _ := get(t, e.client, e.base+"/auth/login")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login = %d", resp.StatusCode)
	}
	for name, q := range map[string]string{"wrong state": "?code=x&state=nope", "no state": "?code=x", "idp error": "?error=access_denied"} {
		r, _ := get(t, e.client, e.base+"/auth/callback"+q)
		if r.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: callback = %d, want 400", name, r.StatusCode)
		}
	}
	fresh := startLogin(t, nil)
	if r, _ := get(t, fresh.client, fresh.base+"/auth/callback?code=x&state=y"); r.StatusCode != http.StatusBadRequest {
		t.Errorf("callback without a login in progress = %d, want 400", r.StatusCode)
	}
}

func TestLoginDoesNotRedirectOffSite(t *testing.T) {
	for _, next := range []string{"//evil.example.com/x", "https://evil.example.com", `/\evil.example.com`, "/\t/evil.example.com", "/\x7f/evil.example.com"} {
		e := startLogin(t, nil)
		resp, _ := get(t, e.client, e.base+"/auth/login?next="+url.QueryEscape(next))
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("login = %d", resp.StatusCode)
		}
		final, _ := e.follow(t, e.base+"/auth/login?next="+url.QueryEscape(next))
		if final.StatusCode != http.StatusOK || final.Request.URL.Host != strings.TrimPrefix(e.base, "http://") {
			t.Errorf("next %q ended at %s (%d), want a page on this host", next, final.Request.URL, final.StatusCode)
		}
	}
}

func TestLogoutEndsTheSessionAndNeedsTheCSRFToken(t *testing.T) {
	e := startLogin(t, nil)
	e.login(t)
	u, _ := url.Parse(e.base)
	var csrf string
	for _, c := range e.client.Jar.Cookies(u) {
		if c.Name == "anyrag_csrf" {
			csrf = c.Value
		}
	}
	if csrf == "" {
		t.Fatal("no csrf cookie issued")
	}
	var logoutBody string
	post := func(token string) *http.Response {
		resp, err := e.client.PostForm(e.base+"/auth/logout", url.Values{"csrf": {token}})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		logoutBody = string(b)
		_ = resp.Body.Close()
		return resp
	}
	if resp := post("wrong"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("logout with a wrong token = %d, want 403", resp.StatusCode)
	}
	if resp, _ := get(t, e.client, e.base+"/collections"); resp.StatusCode != http.StatusOK {
		t.Fatalf("session did not survive a rejected logout: %d", resp.StatusCode)
	}
	// The end session endpoint is another origin: a form POST that redirects
	// there is blocked by form-action 'self' in Chromium, so the POST answers
	// with a page of this site that carries the browser on.
	hint := e.issuer.URL + "/logout?client_id=" + testClientID + "&amp;id_token_hint="
	if resp := post(csrf); resp.StatusCode != http.StatusOK || resp.Header.Get("Location") != "" ||
		!strings.Contains(logoutBody, `<meta http-equiv="refresh" content="0;url=`+hint) || !strings.Contains(logoutBody, `<a href="`+hint) {
		t.Errorf("logout = %d Location %q: %s", resp.StatusCode, resp.Header.Get("Location"), logoutBody)
	}
	if e.issuer.Revokes() != 1 {
		t.Errorf("the refresh token was revoked %d times, want 1", e.issuer.Revokes())
	}
	if resp, _ := get(t, e.client, e.base+"/collections"); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("after logout GET /collections = %d, want redirect to login", resp.StatusCode)
	}
}

// walkToCallback starts a login and returns the callback URL the issuer sent
// the browser to, without calling it.
func (e *loginEnv) walkToCallback(t *testing.T) string {
	t.Helper()
	u := e.base + "/auth/login"
	for range 10 {
		resp, _ := get(t, e.client, u)
		next, err := resp.Request.URL.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		if next.Path == "/auth/callback" {
			return next.String()
		}
		u = next.String()
	}
	t.Fatal("no callback redirect")
	return ""
}

func TestCallbackRejectsBadIDTokens(t *testing.T) {
	cases := map[string]map[string]any{
		"mismatched nonce": {"sub": "alice", "nonce": "not-the-nonce"},
		"wrong audience":   {"sub": "alice", "aud": "another-client"},
	}
	for name, claims := range cases {
		t.Run(name, func(t *testing.T) {
			e := startLogin(t, nil)
			e.issuer.SetLogin(claims)
			cb := e.walkToCallback(t)
			if r, _ := get(t, e.client, cb); r.StatusCode != http.StatusBadRequest {
				t.Errorf("callback = %d, want 400", r.StatusCode)
			}
			if r, _ := get(t, e.client, e.base+"/collections"); r.StatusCode != http.StatusSeeOther {
				t.Errorf("GET /collections = %d, want redirect to login (no session)", r.StatusCode)
			}
		})
	}
}

func TestLoginCookieCannotBeReplayed(t *testing.T) {
	e := startLogin(t, nil)
	cb := e.walkToCallback(t)
	u, _ := url.Parse(cb) // the login cookie is sent to the callback path only
	var login *http.Cookie
	for _, c := range e.client.Jar.Cookies(u) {
		if strings.HasPrefix(c.Name, "anyrag_login_") {
			login = c
		}
	}
	if login == nil {
		t.Fatal("no login cookie")
	}
	if r, _ := get(t, e.client, cb); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("first callback = %d, want 303", r.StatusCode)
	}
	if r, _ := get(t, e.client, cb); r.StatusCode != http.StatusBadRequest {
		t.Errorf("replayed callback = %d, want 400", r.StatusCode)
	}
	// An attacker holding the old cookie value does no better.
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(u, []*http.Cookie{{Name: login.Name, Value: login.Value, Path: "/auth/callback"}})
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if r, _ := get(t, c, cb); r.StatusCode != http.StatusBadRequest {
		t.Errorf("replay with the old cookie = %d, want 400", r.StatusCode)
	}
}

func TestBearerHeaderStillAuthenticatesUIRoutes(t *testing.T) {
	e := startLogin(t, nil)
	tok := e.issuer.Token(t, map[string]any{"sub": "bob", "groups": []string{"ops"}})
	resp, body := get(t, e.client, e.base+"/collections", "Authorization", "Bearer "+tok)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "bob") {
		t.Fatalf("bearer GET /collections = %d: %s", resp.StatusCode, body)
	}
	if p := e.svc.principal(); p.Subject != "bob" {
		t.Errorf("principal = %+v", p)
	}
}

func (e *loginEnv) csrf(t *testing.T) string {
	t.Helper()
	u, _ := url.Parse(e.base)
	for _, c := range e.client.Jar.Cookies(u) {
		if c.Name == "anyrag_csrf" {
			return c.Value
		}
	}
	t.Fatal("no csrf cookie issued")
	return ""
}

func (e *loginEnv) pick(t *testing.T, tenant string) int {
	t.Helper()
	resp, err := e.client.PostForm(e.base+"/auth/tenant", url.Values{"csrf": {e.csrf(t)}, "tenant": {tenant}, "next": {"/collections"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestTenantPickerShowsOnlyWhenSeveralTenantsAreGranted(t *testing.T) {
	one := startLogin(t, nil, config.Tenancy{DefaultTenant: "default", Tenants: []config.TenantConfig{
		{Name: "acme", Groups: []string{"eng"}}, {Name: "beta", Groups: []string{"ops"}},
	}})
	one.login(t)
	if _, body := get(t, one.client, one.base+"/collections"); strings.Contains(body, `name="tenant"`) {
		t.Errorf("picker shown to a user with one tenant: %s", body)
	}
	plain := startLogin(t, nil)
	plain.login(t)
	if _, body := get(t, plain.client, plain.base+"/collections"); strings.Contains(body, `name="tenant"`) {
		t.Errorf("picker shown without tenancy.tenants: %s", body)
	}
	many := startLogin(t, nil, config.Tenancy{DefaultTenant: "default", Tenants: []config.TenantConfig{
		{Name: "acme", Groups: []string{"eng"}}, {Name: "beta", Groups: []string{"eng"}}, {Name: "gamma", Groups: []string{"ops"}},
	}})
	resp, body := many.follow(t, many.base+"/collections")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Your login is in several tenants") {
		t.Fatalf("several tenants without a choice = %d, want the choose-a-tenant page", resp.StatusCode)
	}
	for _, want := range []string{`name="tenant"`, `id="tenant-select" required`, `value="acme"`, `value="beta"`} {
		if !strings.Contains(body, want) {
			t.Errorf("picker lacks %s: %s", want, body)
		}
	}
	if strings.Contains(body, `value="gamma"`) {
		t.Errorf("picker offers a tenant the user is not granted: %s", body)
	}
}

func TestTenantPickerChoiceSelectsTheTenantOfEveryRequest(t *testing.T) {
	e := startLogin(t, nil, config.Tenancy{DefaultTenant: "default", Tenants: []config.TenantConfig{
		{Name: "acme", Groups: []string{"eng"}}, {Name: "beta", Groups: []string{"eng"}}, {Name: "gamma", Groups: []string{"ops"}},
	}})
	e.follow(t, e.base+"/collections") // log in; 403 until a tenant is picked
	if code := e.pick(t, "beta"); code != http.StatusSeeOther {
		t.Fatalf("pick beta = %d, want 303", code)
	}
	if resp, body := get(t, e.client, e.base+"/collections"); resp.StatusCode != http.StatusOK || !strings.Contains(body, `<option value="beta" selected>`) {
		t.Fatalf("after pick = %d: %s", resp.StatusCode, body)
	}
	if p := e.svc.principal(); p.TenantID != "beta" {
		t.Errorf("tenant = %q, want beta", p.TenantID)
	}
	if code := e.pick(t, "acme"); code != http.StatusSeeOther {
		t.Fatalf("pick acme = %d, want 303", code)
	}
	get(t, e.client, e.base+"/collections")
	if p := e.svc.principal(); p.TenantID != "acme" {
		t.Errorf("tenant = %q, want acme", p.TenantID)
	}
}

func TestTenantPickerRejectsATenantThatIsNotGranted(t *testing.T) {
	e := startLogin(t, nil, config.Tenancy{DefaultTenant: "default", Tenants: []config.TenantConfig{
		{Name: "acme", Groups: []string{"eng"}}, {Name: "beta", Groups: []string{"eng"}}, {Name: "gamma", Groups: []string{"ops"}},
	}})
	e.follow(t, e.base+"/collections")
	e.pick(t, "acme")
	if code := e.pick(t, "gamma"); code != http.StatusForbidden {
		t.Errorf("pick gamma = %d, want 403", code)
	}
	if resp, _ := get(t, e.client, e.base+"/collections"); resp.StatusCode != http.StatusOK || e.svc.principal().TenantID != "acme" {
		t.Errorf("a refused pick changed the tenant: %d %+v", resp.StatusCode, e.svc.principal())
	}
}

func TestTenantPickerNeedsTheCSRFToken(t *testing.T) {
	e := startLogin(t, nil, config.Tenancy{DefaultTenant: "default", Tenants: []config.TenantConfig{
		{Name: "acme", Groups: []string{"eng"}}, {Name: "beta", Groups: []string{"eng"}},
	}})
	e.follow(t, e.base+"/collections")
	resp, err := e.client.PostForm(e.base+"/auth/tenant", url.Values{"csrf": {"wrong"}, "tenant": {"acme"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("pick without the csrf token = %d, want 403", resp.StatusCode)
	}
}

var multiTenancy = config.Tenancy{DefaultTenant: "default", Tenants: []config.TenantConfig{
	{Name: "acme", Groups: []string{"eng"}}, {Name: "beta", Groups: []string{"eng"}},
}}

func TestUnusableTenantCookieIsIgnored(t *testing.T) {
	cases := map[string]func(t *testing.T) *loginEnv{
		"sealed for another subject": func(t *testing.T) *loginEnv {
			alice := startLogin(t, nil, multiTenancy)
			alice.follow(t, alice.base+"/collections")
			alice.pick(t, "beta")
			bob := startLogin(t, nil, multiTenancy)
			bob.issuer.SetLogin(map[string]any{"sub": "bob", "groups": []string{"eng"}})
			bob.follow(t, bob.base+"/collections")
			bob.setCookie(alice.cookie(t, "anyrag_tenant").Value)
			return bob
		},
		"garbage": func(t *testing.T) *loginEnv {
			e := startLogin(t, nil, multiTenancy)
			e.follow(t, e.base+"/collections")
			e.setCookie("not-a-choice")
			return e
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			if resp, body := get(t, e.client, e.base+"/collections"); resp.StatusCode != http.StatusOK || !strings.Contains(body, "Your login is in several tenants") {
				t.Errorf("GET /collections = %d, want the choose-a-tenant page (cookie ignored)", resp.StatusCode)
			}
		})
	}
}

func TestSelectionHeaderWinsOverTheTenantCookie(t *testing.T) {
	e := startLogin(t, nil, multiTenancy)
	e.follow(t, e.base+"/collections")
	e.pick(t, "beta")
	if resp, _ := get(t, e.client, e.base+"/collections", rag.TenantHeader, "acme"); resp.StatusCode != http.StatusOK {
		t.Fatalf("GET with header = %d, want 200", resp.StatusCode)
	}
	if p := e.svc.principal(); p.TenantID != "acme" {
		t.Errorf("tenant = %q, want acme (header over cookie)", p.TenantID)
	}
}
