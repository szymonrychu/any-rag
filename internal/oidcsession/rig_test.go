package oidcsession_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/oidcsession"
	"github.com/szymonrychu/any-rag/internal/oidcsession/storetest"
)

// clock is the time of the issuer and the managers, moved by the tests.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// flaky is a Store whose Get can fail.
type flaky struct {
	*storetest.Memory
	fail atomicErr
}

type atomicErr struct {
	mu  sync.Mutex
	err error
}

func (a *atomicErr) set(err error) { a.mu.Lock(); a.err = err; a.mu.Unlock() }
func (a *atomicErr) get() error    { a.mu.Lock(); defer a.mu.Unlock(); return a.err }

func (f *flaky) Get(ctx context.Context, id string) (oidcsession.Record, bool, error) {
	if err := f.fail.get(); err != nil {
		return oidcsession.Record{}, false, err
	}
	return f.Memory.Get(ctx, id)
}

// rig is an issuer with lifetimes of a minute, rotation on, a store shared by
// two managers (two replicas) and a server that exposes them. A request picks
// its manager with the X-Mgr header (0 or 1).
type rig struct {
	t      *testing.T
	iss    *authtest.Issuer
	clock  *clock
	store  *flaky
	mgrs   []*oidcsession.Manager
	srv    *httptest.Server
	client *http.Client
	logs   *logBuf
}

type logBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

const redirectPath = "/callback"

// identity is what the test app keeps of a login.
type identity struct {
	Groups []string `json:"g"`
}

func newRig(t *testing.T, tweak ...func(*rig, *oidcsession.Config)) *rig {
	t.Helper()
	r := &rig{t: t, clock: &clock{t: time.Now()}, store: &flaky{Memory: storetest.NewMemory()}, logs: &logBuf{}}
	r.iss = authtest.New(t)
	r.iss.SetClock(r.clock.Now)
	r.iss.SetLifetimes(time.Minute, 10*time.Minute)
	r.iss.SetRotation(true)
	r.iss.SetLogin(map[string]any{"sub": "alice", "groups": []string{"eng"}})
	r.srv = httptest.NewUnstartedServer(nil)
	for range 2 {
		cfg := oidcsession.Config{
			Issuer: r.iss.URL, ClientID: "app", RedirectURL: "http://" + r.srv.Listener.Addr().String() + redirectPath,
			Key: strings.Repeat("k", 32), Name: "app", Store: r.store, Now: r.clock.Now,
			Log: slogTo(r.logs),
			Map: func(claims map[string]any, _ string) (json.RawMessage, error) {
				var g []string
				for _, v := range claims["groups"].([]any) {
					g = append(g, v.(string))
				}
				return json.Marshal(identity{Groups: g})
			},
		}
		for _, f := range tweak {
			f(r, &cfg)
		}
		m, err := oidcsession.New(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		r.mgrs = append(r.mgrs, m)
	}
	mux := http.NewServeMux()
	mgr := func(req *http.Request) *oidcsession.Manager {
		return r.mgrs[map[string]int{"1": 1}[req.Header.Get("X-Mgr")]]
	}
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, req *http.Request) { mgr(req).Start(w, req, req.URL.Query().Get("next")) })
	mux.HandleFunc("GET "+redirectPath, func(w http.ResponseWriter, req *http.Request) {
		l, err := mgr(req).Callback(w, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("X-Previous", l.Previous.Subject)
		http.Redirect(w, req, l.Next, http.StatusSeeOther)
	})
	mux.HandleFunc("GET /who", func(w http.ResponseWriter, req *http.Request) {
		s, err := mgr(req).Current(req)
		answer(w, s, err)
	})
	mux.HandleFunc("GET /peek", func(w http.ResponseWriter, req *http.Request) {
		s, err := mgr(req).Peek(req)
		answer(w, s, err)
	})
	mux.HandleFunc("POST /logout", func(w http.ResponseWriter, req *http.Request) {
		to, err := mgr(req).Logout(w, req)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		http.Redirect(w, req, to, http.StatusSeeOther)
	})
	r.srv.Config.Handler = mux
	r.srv.Start()
	t.Cleanup(r.srv.Close)
	jar, _ := cookiejar.New(nil)
	r.client = &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return r
}

// answer maps a session error to a status: 200 with the groups, 401 ended or
// none, 503 unavailable, 502 not renewed, 500 anything else.
func answer(w http.ResponseWriter, s oidcsession.Session, err error) {
	switch {
	case err == nil:
		var id identity
		_ = json.Unmarshal(s.Identity, &id)
		_, _ = fmt.Fprintf(w, "%s %s %d", s.Subject, strings.Join(id.Groups, ","), s.ExpiresAt.Unix())
	case errors.Is(err, oidcsession.ErrEnded):
		http.Error(w, "ended", http.StatusUnauthorized)
	case errors.Is(err, oidcsession.ErrNoSession):
		http.Error(w, "none", http.StatusUnauthorized)
	case errors.Is(err, oidcsession.ErrUnavailable):
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	case errors.Is(err, oidcsession.ErrNotRenewed):
		http.Error(w, "not renewed", http.StatusBadGateway)
	default:
		http.Error(w, "error", http.StatusInternalServerError)
	}
}

func (r *rig) do(method, path string, hdr ...string) (*http.Response, string) {
	r.t.Helper()
	req, _ := http.NewRequest(method, r.srv.URL+path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := r.client.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// walk follows redirects through the issuer until one lands on this server's
// path, which it does not follow, and returns that response.
func (r *rig) walk(u string) *http.Response {
	r.t.Helper()
	for range 6 {
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		resp, err := r.client.Do(req)
		if err != nil {
			r.t.Fatal(err)
		}
		_ = resp.Body.Close()
		loc, err := resp.Request.URL.Parse(resp.Header.Get("Location"))
		if resp.StatusCode/100 != 3 || err != nil {
			return resp
		}
		if strings.HasPrefix(loc.String(), r.srv.URL) && loc.Path != redirectPath {
			return resp
		}
		u = loc.String()
	}
	r.t.Fatal("too many redirects")
	return nil
}

// login signs in through the issuer and the callback and returns the callback response.
func (r *rig) login(next string) *http.Response {
	r.t.Helper()
	resp := r.walk(r.srv.URL + "/login?next=" + url.QueryEscape(next))
	if resp.StatusCode != http.StatusSeeOther {
		r.t.Fatalf("login ended with %d at %s", resp.StatusCode, resp.Request.URL)
	}
	return resp
}

func (r *rig) status(path string, hdr ...string) (int, string) {
	r.t.Helper()
	resp, body := r.do(http.MethodGet, path, hdr...)
	return resp.StatusCode, body
}

func (r *rig) want(code int, path string, hdr ...string) string {
	r.t.Helper()
	got, body := r.status(path, hdr...)
	if got != code {
		r.t.Fatalf("GET %s = %d %q, want %d", path, got, body, code)
	}
	return body
}

func (r *rig) cookie(name string) string {
	u, _ := url.Parse(r.srv.URL)
	for _, c := range r.client.Jar.Cookies(u) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

// idOf is the row id of the browser's session cookie.
func idOf(t *testing.T, r *rig) string {
	t.Helper()
	return oidcsession.HandleID(r.cookie("app_session"))
}

// openData is the plain text of a row's sealed data.
func openData(t *testing.T, r *rig, rec oidcsession.Record) string {
	t.Helper()
	return oidcsession.OpenForTest(t, r.mgrs[0], rec)
}

func originOf(r *rig) (oidcsession.Session, bool) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "app_session", Value: r.cookie("app_session")})
	return r.mgrs[0].Origin(req)
}
