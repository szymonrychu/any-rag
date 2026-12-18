package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/client"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/login"
	"github.com/szymonrychu/any-rag/internal/login/logintest"
	"github.com/szymonrychu/any-rag/internal/rag"
)

func newClient(t *testing.T, h http.HandlerFunc, token string) *client.Service {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	s, err := client.New(srv.URL, token, client.WithPollInterval(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The remote derives the principal from the token: the client sends the
// bearer token and nothing about the local principal (no subject, tenant or
// groups), so a local identity can never choose a tenant on the remote.
func TestRequestsCarryOnlyTheBearerTokenNotTheLocalPrincipal(t *testing.T) {
	var got http.Header
	s := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		_, _ = w.Write([]byte(`{"subject":"remote-user","tenant_id":"acme","groups":[],"admin":false}`))
	}, "tok-1")
	local := rag.Principal{Subject: "local-sub", TenantID: "other-tenant", Groups: []string{"g1"}, Admin: true, AllGroups: true}
	who, err := s.Whoami(context.Background(), local)
	if err != nil {
		t.Fatal(err)
	}
	if who.Subject != "remote-user" || who.TenantID != "acme" {
		t.Fatalf("whoami = %+v, want the remote's principal", who)
	}
	if got.Get("Authorization") != "Bearer tok-1" {
		t.Fatalf("Authorization = %q", got.Get("Authorization"))
	}
	for k, v := range got {
		for _, val := range v {
			for _, leak := range []string{"local-sub", "other-tenant", "g1"} {
				if strings.Contains(val, leak) {
					t.Errorf("header %s carries the local principal: %q", k, val)
				}
			}
		}
	}
}

func TestNoTokenSendsNoAuthorizationHeader(t *testing.T) {
	var auth string
	s := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`[]`))
	}, "")
	if _, err := s.ListCollections(context.Background(), rag.Principal{}); err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		t.Fatalf("Authorization = %q, want none", auth)
	}
}

func TestStatusesMapToServiceErrors(t *testing.T) {
	for _, tc := range []struct {
		code int
		want error
	}{
		{401, rag.ErrUnauthenticated},
		{403, rag.ErrForbidden},
		{404, rag.ErrNotFound},
		{409, rag.ErrExists},
		{400, rag.ErrInvalid},
		{501, rag.ErrNotImplemented},
	} {
		s := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.code)
			_, _ = w.Write([]byte(`{"error":"fixed message"}`))
		}, "secret-token")
		_, err := s.Job(context.Background(), rag.Principal{}, "j1")
		if !errors.Is(err, tc.want) {
			t.Errorf("status %d: err = %v, want %v", tc.code, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "secret-token") {
			t.Errorf("status %d: error leaks the token: %v", tc.code, err)
		}
	}
}

func TestOpenRefusesATokenOverCleartextToARemoteHost(t *testing.T) {
	for _, tc := range []struct {
		url, token string
		ok         bool
	}{
		{"http://rag.example.com", "tok", false},
		{"https://rag.example.com", "tok", true},
		{"http://rag.example.com", "", true},
		{"http://127.0.0.1:7878", "tok", true},
		{"http://localhost:7878", "tok", true},
		{"https://user:pw@rag.example.com", "", false},
		{"ftp://rag.example.com", "", false},
		{"rag.example.com", "", false},
	} {
		cfg := config.Default()
		cfg.Remote = config.Remote{URL: tc.url, Token: tc.token}
		_, _, err := client.Open(&cfg)
		if (err == nil) != tc.ok {
			t.Errorf("Open(%s, token %q) err = %v, want ok=%v", tc.url, tc.token, err, tc.ok)
		}
		if err != nil && !errors.Is(err, config.ErrInvalid) {
			t.Errorf("Open(%s) err = %v, want a config error", tc.url, err)
		}
	}
}

func TestIngestUploadsFilesAndWaitPollsEveryJobUntilDone(t *testing.T) {
	var polls atomic.Int32
	var uploaded []string
	s := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/collections/notes/documents":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("upload is not multipart: %v", err)
			}
			for _, fh := range r.MultipartForm.File["file"] {
				_, disp, _ := mime.ParseMediaType(fh.Header.Get("Content-Disposition"))
				uploaded = append(uploaded, disp["filename"])
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"job_ids":["j1","j2"],"unchanged":["same.md"]}`))
		case r.URL.Path == "/api/v1/jobs/j1", r.URL.Path == "/api/v1/jobs/j2":
			st := "running"
			if polls.Add(1) > 4 {
				st = "done"
			}
			_ = json.NewEncoder(w).Encode(rag.Job{ID: rag.JobID(r.URL.Path[len("/api/v1/jobs/"):]), Status: rag.JobStatus(st)})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}, "")
	res, err := s.Ingest(context.Background(), rag.Principal{}, rag.IngestRequest{Collection: "notes", Wait: true,
		Files: []rag.IngestFile{{Path: "sub/a.md", Content: []byte("# A\n")}, {Path: "b.md", Content: []byte("# B\n")}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.JobIDs) != 2 || len(res.Unchanged) != 1 {
		t.Fatalf("result = %+v", res)
	}
	if strings.Join(uploaded, ",") != "sub/a.md,b.md" {
		t.Fatalf("uploaded names = %v, want the document paths", uploaded)
	}
	if polls.Load() <= 4 {
		t.Fatalf("polled %d times, want polling until both jobs are done", polls.Load())
	}
}

func TestIngestWithoutWaitDoesNotPoll(t *testing.T) {
	s := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"job_ids":["j1"]}`))
	}, "")
	if _, err := s.Ingest(context.Background(), rag.Principal{}, rag.IngestRequest{Collection: "notes", Files: []rag.IngestFile{{Path: "a.md", Content: []byte("x")}}}); err != nil {
		t.Fatal(err)
	}
}

func TestIngestWaitFailsWhenAJobFails(t *testing.T) {
	for _, st := range []string{"failed", "dead"} {
		s := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"job_ids":["j1"]}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"j1","status":"` + st + `","last_error":"boom"}`))
		}, "")
		_, err := s.Ingest(context.Background(), rag.Principal{}, rag.IngestRequest{Collection: "notes", Wait: true, Files: []rag.IngestFile{{Path: "a.md", Content: []byte("x")}}})
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Errorf("status %s: err = %v, want the job's error", st, err)
		}
	}
}

func TestIngestWaitStopsWhenTheContextIsCancelled(t *testing.T) {
	s := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"job_ids":["j1"]}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"j1","status":"running"}`))
	}, "")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := s.Ingest(ctx, rag.Principal{}, rag.IngestRequest{Collection: "notes", Wait: true, Files: []rag.IngestFile{{Path: "a.md", Content: []byte("x")}}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the context error", err)
	}
}

func TestDocumentPathsAreEscapedPerSegment(t *testing.T) {
	var raw string
	s := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		raw = r.URL.EscapedPath()
		_, _ = w.Write([]byte(`{"path":"a b/c#d.md"}`))
	}, "")
	if _, err := s.GetDocument(context.Background(), rag.Principal{}, rag.DocRef{Collection: "notes", Path: "a b/c#d.md"}, rag.GetOptions{}); err != nil {
		t.Fatal(err)
	}
	if raw != "/api/v1/collections/notes/documents/a%20b/c%23d.md" {
		t.Fatalf("escaped path = %q", raw)
	}
}

// An https remote that redirects to http must not get the token in cleartext.
func TestRedirectToCleartextNeverSendsTheToken(t *testing.T) {
	var leaked atomic.Bool
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leaked.Store(true)
		}
	}))
	t.Cleanup(plain.Close)
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(tls.Close)
	s, err := client.New(tls.URL, "tok", client.WithHTTPClient(tls.Client()))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Search(context.Background(), rag.Principal{}, rag.SearchRequest{Query: "q"})
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Errorf("err = %v, want a redirect refusal", err)
	}
	if leaked.Load() {
		t.Error("token reached the cleartext server")
	}
}

func TestNewRefusesUserinfoInTheURL(t *testing.T) {
	for _, u := range []string{"https://user:pw@rag.example.com", "https://user@rag.example.com"} {
		_, err := client.New(u, "")
		if err == nil || !errors.Is(err, config.ErrInvalid) || strings.Contains(err.Error(), "pw") {
			t.Errorf("New(%s) err = %v, want a config error without the secret", u, err)
		}
	}
}

// A caller-supplied client with the default redirect policy must not weaken
// the refusal: the token never reaches the redirect target.
func TestWithHTTPClientCannotWeakenTheRedirectRefusal(t *testing.T) {
	var leaked atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leaked.Store(true)
		}
	}))
	t.Cleanup(target.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(origin.Close)
	permissive := &http.Client{} // CheckRedirect nil: follows up to 10 redirects
	s, err := client.New(origin.URL, "tok", client.WithHTTPClient(permissive))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Search(context.Background(), rag.Principal{}, rag.SearchRequest{Query: "q"})
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Errorf("err = %v, want a redirect refusal", err)
	}
	if leaked.Load() {
		t.Error("token reached the redirect target")
	}
}

// loggedIn serves whoami behind an issuer's access tokens, with one login of
// the server cached, and returns a client that uses the cached login.
func loggedIn(t *testing.T) (*client.Service, *logintest.Issuer, *logintest.Clock, *login.Cache, string) {
	t.Helper()
	clock := &logintest.Clock{}
	iss := logintest.New(t, clock)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !iss.Valid(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
			http.Error(w, `{"error":"unauthenticated"}`, http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"subject":"alice","tenant_id":"default","groups":[],"admin":false}`))
	}))
	t.Cleanup(ts.Close)
	cache := login.NewCache(filepath.Join(t.TempDir(), "tokens.json"))
	if err := cache.Save(ts.URL, iss.Login()); err != nil {
		t.Fatal(err)
	}
	src := login.NewSource(cache, ts.URL, iss.Params(), login.WithClock(clock.Now))
	c, err := client.New(ts.URL, "", client.WithLogin(src))
	if err != nil {
		t.Fatal(err)
	}
	return c, iss, clock, cache, ts.URL
}

func TestOneClientOutlivesSeveralTokenLifetimes(t *testing.T) {
	c, iss, clock, _, _ := loggedIn(t)
	for i := range 6 {
		clock.Advance(45 * time.Second)
		if w, err := c.Whoami(t.Context(), rag.Principal{}); err != nil || w.Subject != "alice" {
			t.Fatalf("call %d: %+v %v", i, w, err)
		}
	}
	if iss.Refreshes() != 6 {
		t.Fatalf("%d refreshes", iss.Refreshes())
	}
}

func TestEndedLoginSaysLoginRequiredUntilANewLogin(t *testing.T) {
	c, iss, clock, cache, url := loggedIn(t)
	iss.SetEnded(true)
	clock.Advance(2 * time.Minute)
	_, err := c.Whoami(t.Context(), rag.Principal{})
	var ref *rag.Refusal
	if !errors.Is(err, login.ErrLoginRequired) || !errors.As(err, &ref) || ref.Text != login.ErrLoginRequired.Error() || err.Error() != login.ErrLoginRequired.Error() {
		t.Fatalf("err %v", err)
	}
	if err := cache.Save(url, iss.Login()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Whoami(t.Context(), rag.Principal{}); err != nil {
		t.Fatalf("after a new login: %v", err)
	}
}

func TestCachedLoginIsNotSentOverCleartextHTTP(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	cache, err := login.DefaultCache()
	if err != nil {
		t.Fatal(err)
	}
	const url = "http://rag.example.com"
	if err := cache.Save(url, login.Entry{AccessToken: "cached"}); err != nil {
		t.Fatal(err)
	}
	svc, _, err := client.Open(&config.Config{Remote: config.Remote{URL: url}})
	if err == nil {
		_, err = svc.Whoami(t.Context(), rag.Principal{})
	}
	if !errors.Is(err, config.ErrInvalid) || !strings.Contains(err.Error(), "cleartext") {
		t.Fatalf("err %v", err)
	}
}
