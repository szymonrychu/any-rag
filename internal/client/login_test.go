package client_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/szymonrychu/any-rag/internal/client"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/login"
	"github.com/szymonrychu/any-rag/internal/rag"
)

func TestOpenSendsTheTokenCachedByLoginAndConfigTokenWins(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
	t.Setenv("AppData", dir)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cached-tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"subject":"u"}`))
	}))
	defer srv.Close()
	srvURL := srv.URL
	c, err := login.DefaultCache()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Save(srvURL, login.Entry{AccessToken: "cached-tok"}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Remote = config.Remote{URL: srvURL}
	svc, _, err := client.Open(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Whoami(context.Background(), rag.Principal{}); err != nil {
		t.Fatalf("cached token not sent: %v", err)
	}
	cfg.Remote.Token = "env-tok"
	svc, _, _ = client.Open(&cfg)
	if _, err := svc.Whoami(context.Background(), rag.Principal{}); err == nil {
		t.Fatal("remote.token must take precedence over the cache")
	}
}
