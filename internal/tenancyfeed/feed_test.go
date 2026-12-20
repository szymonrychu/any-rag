package tenancyfeed_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/auth"
	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/tenancyfeed"
)

type fakeFeed struct {
	mu     sync.Mutex
	ids    []string
	raw    string
	status int
	auth   string
}

func (f *fakeFeed) set(status int, ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.ids = status, ids
}

func (f *fakeFeed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = r.Header.Get("Authorization")
	if f.status != http.StatusOK {
		w.WriteHeader(f.status)
		return
	}
	if f.raw != "" {
		_, _ = w.Write([]byte(f.raw))
		return
	}
	projects := map[string]any{}
	for _, id := range f.ids {
		projects[id] = map[string]any{"title": id, "agents": []string{}, "source": "console"}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"projects": projects, "global": map[string]any{"agents": map[string]any{}}})
}

type fixture struct {
	feed  *fakeFeed
	f     *tenancyfeed.Follower
	v     *auth.Verifier
	now   time.Time
	swaps [][]config.TenantConfig
}

func newFixture(t *testing.T, reserved ...string) *fixture {
	t.Helper()
	srv := &fakeFeed{status: http.StatusOK}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	declared := []config.TenantConfig{{Name: "acme", Groups: []string{"acme-users"}}}
	v, err := auth.New(context.Background(), config.Auth{OIDC: config.OIDC{Issuer: authtest.New(t).URL, Audience: authtest.Audience}},
		config.Tenancy{DefaultTenant: "default", Tenants: declared}, func(p rag.Principal) rag.Principal { return p })
	if err != nil {
		t.Fatal(err)
	}
	fx := &fixture{feed: srv, v: v, now: time.Unix(1000, 0)}
	cfg := config.Feed{URL: ts.URL, TokenFile: token, Every: 30 * time.Second, Stale: 5 * time.Minute, Groups: []string{"feed-users"}, Reserved: reserved}
	fx.f = tenancyfeed.New(cfg, declared, func(_ context.Context, all []config.TenantConfig) error {
		fx.swaps = append(fx.swaps, all)
		v.SetTenants(all)
		return nil
	}, tenancyfeed.WithClock(func() time.Time { return fx.now }))
	return fx
}

func (fx *fixture) selects(tenant string) bool {
	p := rag.Principal{Subject: "s", Groups: []string{"feed-users", "acme-users"}}
	_, err := fx.v.Select(p, tenant)
	return err == nil
}

func (fx *fixture) onlyFeed(tenant string) bool {
	p := rag.Principal{Subject: "s", Groups: []string{"feed-users"}}
	_, err := fx.v.Select(p, tenant)
	return err == nil
}

func TestANewIDIsAcceptedAndARemovedOneRefusedAfterThePoll(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	if fx.selects("p1") {
		t.Fatal("p1 accepted before the feed lists it")
	}
	fx.feed.set(http.StatusOK, "p1")
	fx.f.Poll(ctx)
	if !fx.onlyFeed("p1") {
		t.Fatal("p1 refused after the feed listed it")
	}
	if fx.feed.auth != "Bearer tok" {
		t.Fatalf("Authorization = %q, want the token file content as a bearer", fx.feed.auth)
	}
	fx.feed.set(http.StatusOK)
	fx.f.Poll(ctx)
	if fx.selects("p1") {
		t.Fatal("p1 still accepted after the feed dropped it")
	}
	if !fx.selects("acme") {
		t.Fatal("declared acme refused")
	}
}

func TestDeclaredAndReservedIDsInTheFeedAreNotAdded(t *testing.T) {
	fx := newFixture(t, "ops")
	fx.feed.set(http.StatusOK, "acme", "ops", "p1", "Bad Id")
	fx.f.Poll(context.Background())
	if len(fx.swaps) != 1 || len(fx.swaps[0]) != 2 {
		t.Fatalf("swaps = %+v, want one swap with acme and p1", fx.swaps)
	}
	if fx.onlyFeed("acme") {
		t.Fatal("feed groups were granted on the declared tenant acme")
	}
	if fx.selects("ops") || fx.selects("Bad Id") {
		t.Fatal("a reserved or malformed id was accepted")
	}
}

func TestStaleFeedDropsFeedTenantsAndKeepsDeclaredOnes(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	fx.feed.set(http.StatusOK, "p1")
	fx.f.Poll(ctx)
	fx.feed.set(http.StatusServiceUnavailable)
	fx.now = fx.now.Add(4 * time.Minute)
	fx.f.Poll(ctx)
	if !fx.onlyFeed("p1") {
		t.Fatal("p1 dropped before stale elapsed")
	}
	fx.now = fx.now.Add(2 * time.Minute)
	fx.f.Poll(ctx)
	if fx.selects("p1") {
		t.Fatal("p1 still accepted after the feed was stale")
	}
	if !fx.selects("acme") {
		t.Fatal("declared acme refused while the feed is down")
	}
	fx.feed.set(http.StatusOK, "p1")
	fx.f.Poll(ctx)
	if !fx.onlyFeed("p1") {
		t.Fatal("p1 not restored when the feed answered again")
	}
}

func TestDeclaredTenantsNeverDependOnTheFeed(t *testing.T) {
	fx := newFixture(t)
	fx.feed.set(http.StatusInternalServerError)
	fx.now = fx.now.Add(time.Hour)
	fx.f.Poll(context.Background())
	if !fx.selects("acme") {
		t.Fatal("declared acme refused with the feed never answering")
	}
}

func TestABodyWithoutProjectsIsAFailedPoll(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	fx.feed.set(http.StatusOK, "p1")
	fx.f.Poll(ctx)
	fx.feed.mu.Lock()
	fx.feed.raw = `{"global":{}}`
	fx.feed.mu.Unlock()
	fx.f.Poll(ctx)
	if !fx.onlyFeed("p1") {
		t.Fatal("p1 dropped by a 200 without a projects key before stale elapsed")
	}
	fx.now = fx.now.Add(5*time.Minute + time.Second)
	fx.f.Poll(ctx)
	if fx.selects("p1") {
		t.Fatal("p1 still accepted after stale elapsed")
	}
}
