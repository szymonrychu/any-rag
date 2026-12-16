package storetest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/oidcsession"
	sessiontest "github.com/szymonrychu/any-rag/internal/oidcsession/storetest"
)

// RunSessions runs the session store contract and the browser-going-away case
// against the Sessions of the stores open returns.
func RunSessions(t *testing.T, open Opener) {
	t.Run("Contract", func(t *testing.T) {
		sessiontest.Run(t, func(t *testing.T) oidcsession.Store { return open(t).Sessions() })
	})
	t.Run("RefreshSurvivesTheBrowserGoingAway", func(t *testing.T) { browserGoesAwayDuringTheTokenCall(t, open) })
}

// browserGoesAwayDuringTheTokenCall ends the request context while the issuer
// is slow to answer a refresh (rotation on): the new refresh token must still
// reach the database, so the next refresh does not use the spent one.
func browserGoesAwayDuringTheTokenCall(t *testing.T, open Opener) {
	t.Helper()
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	iss := authtest.New(t)
	iss.SetClock(clock)
	iss.SetLifetimes(time.Minute, 10*time.Minute)
	iss.SetRotation(true)
	iss.SetLogin(map[string]any{"sub": "alice"})
	srv := httptest.NewUnstartedServer(nil)
	m, err := oidcsession.New(t.Context(), oidcsession.Config{
		Issuer: iss.URL, ClientID: "app", RedirectURL: "http://" + srv.Listener.Addr().String() + "/callback",
		Key: strings.Repeat("k", 32), Name: "app", Store: open(t).Sessions(), Now: clock,
		Map: func(map[string]any, string) (json.RawMessage, error) { return json.RawMessage(`{}`), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) { m.Start(w, r, "/") })
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		if _, err := m.Callback(w, r); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
	})
	srv.Config.Handler = mux
	srv.Start()
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(req *http.Request, _ []*http.Request) error {
		if req.URL.Path == "/" {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	if resp, err := client.Get(srv.URL + "/login"); err != nil {
		t.Fatal(err)
	} else {
		_ = resp.Body.Close()
	}
	request := func(ctx context.Context) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/who", nil).WithContext(ctx)
		for _, c := range jar.Cookies(httptest.NewRequest(http.MethodGet, srv.URL, nil).URL) {
			req.AddCookie(c)
		}
		return req
	}
	if _, err := m.Current(request(t.Context())); err != nil {
		t.Fatalf("after the login: %v", err)
	}
	advance(50 * time.Second) // a refresh is due
	iss.SetTokenDelay(400 * time.Millisecond)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for iss.Refreshes() == 0 { // the issuer has spent the refresh token and is slow to answer
			time.Sleep(5 * time.Millisecond)
		}
		cancel() // the browser goes away
	}()
	if _, err := m.Current(request(ctx)); err != nil {
		t.Fatalf("Current = %v", err)
	}
	iss.SetTokenDelay(0)
	advance(50 * time.Second) // due again: the saved refresh token is used, not the spent one
	if _, err := m.Current(request(t.Context())); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	if iss.Refreshes() != 2 {
		t.Errorf("refreshes = %d, want 2", iss.Refreshes())
	}
}
