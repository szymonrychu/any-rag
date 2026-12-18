package login_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/login"
)

// resource records "authorization body" of each request and answers 401 to a
// token in refuse (or to none), else 200.
type resource struct {
	mu     sync.Mutex
	refuse map[string]bool
	all    bool // refuse every request
	seen   []string
}

func (r *resource) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	b, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, req.Header.Get("Authorization")+" "+string(b))
	tok := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	if r.all || tok == "" || r.refuse[tok] {
		w.WriteHeader(http.StatusUnauthorized)
	}
}

// closeSpy counts the response bodies closed.
type closeSpy struct {
	http.RoundTripper
	mu     sync.Mutex
	closed int
}

type spyBody struct {
	io.ReadCloser
	spy *closeSpy
}

func (b spyBody) Close() error {
	b.spy.mu.Lock()
	b.spy.closed++
	b.spy.mu.Unlock()
	return b.ReadCloser.Close()
}

func (s *closeSpy) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := s.RoundTripper.RoundTrip(r)
	if resp != nil {
		resp.Body = spyBody{resp.Body, s}
	}
	return resp, err
}

// served is a resource server with a login cached for it.
type served struct {
	*resource
	url string
	src *login.Source
	spy *closeSpy
	cl  *http.Client
}

func serve(t *testing.T, e *env, cached bool) *served {
	t.Helper()
	res := &resource{refuse: map[string]bool{}}
	srv := httptest.NewServer(res)
	t.Cleanup(srv.Close)
	if cached {
		if err := e.cache.Save(srv.URL, e.iss.Login()); err != nil {
			t.Fatal(err)
		}
	}
	s := &served{resource: res, url: srv.URL, src: e.source(srv.URL), spy: &closeSpy{RoundTripper: http.DefaultTransport}}
	s.cl = &http.Client{Transport: &login.Transport{Source: s.src, Base: s.spy}}
	return s
}

func (s *served) post(t *testing.T, body string) *http.Response {
	t.Helper()
	resp, err := s.cl.Post(s.url, "text/plain", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp
}

func TestTransportRepeatsARefusedRequestOnceWithItsBody(t *testing.T) {
	s := serve(t, newEnv(t), true)
	first, _ := s.src.Token(t.Context())
	s.refuse[first] = true // the server revoked it before it expired
	if resp := s.post(t, "payload"); resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if len(s.seen) != 2 || !strings.HasSuffix(s.seen[0], " payload") || !strings.HasSuffix(s.seen[1], " payload") || s.seen[0] == s.seen[1] {
		t.Fatalf("requests %q", s.seen)
	}
	if s.spy.closed != 2 { // the refused answer and the final one
		t.Fatalf("closed %d bodies", s.spy.closed)
	}
}

func TestTransportNeverRepeatsTwice(t *testing.T) {
	s := serve(t, newEnv(t), true)
	s.all = true
	if resp := s.post(t, "x"); resp.StatusCode != 401 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if len(s.seen) != 2 {
		t.Fatalf("%d requests, want the original and one repeat", len(s.seen))
	}
}

func TestTransportDoesNotRepeatABodyItCannotReplay(t *testing.T) {
	s := serve(t, newEnv(t), true)
	s.all = true
	pr, pw := io.Pipe()
	go func() { _, _ = pw.Write([]byte("stream")); _ = pw.Close() }()
	resp, err := s.cl.Post(s.url, "text/plain", pr)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 401 || len(s.seen) != 1 {
		t.Fatalf("status %d requests %q", resp.StatusCode, s.seen)
	}
}

func TestTransportSendsNoHeaderWithoutALoginAndDoesNotRepeat(t *testing.T) {
	s := serve(t, newEnv(t), false)
	if resp := s.post(t, "x"); resp.StatusCode != 401 || len(s.seen) != 1 || strings.HasPrefix(s.seen[0], "Bearer") {
		t.Fatalf("status %d requests %q", resp.StatusCode, s.seen)
	}
}

func TestTransportLeavesTheCallersRequestAlone(t *testing.T) {
	s := serve(t, newEnv(t), true)
	req, _ := http.NewRequest(http.MethodGet, s.url, nil)
	resp, err := s.cl.Transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if req.Header.Get("Authorization") != "" || !strings.HasPrefix(s.seen[0], "Bearer ") {
		t.Fatalf("caller header %q, sent %q", req.Header.Get("Authorization"), s.seen)
	}
}

func TestTransportFailsWithLoginRequiredWhenTheSessionEnded(t *testing.T) {
	e := newEnv(t)
	s := serve(t, e, true)
	e.iss.SetEnded(true)
	e.clock.Advance(2 * time.Minute)
	_, err := s.cl.Get(s.url)
	if !errors.Is(err, login.ErrLoginRequired) || len(s.seen) != 0 {
		t.Fatalf("got %v, requests %q", err, s.seen)
	}
}
