package login_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/login"
)

const (
	remote   = "https://rag.example.com"
	clientID = "any-rag-cli"
)

func params(f *authtest.Issuer) login.Params {
	return login.Params{Issuer: f.URL, ClientID: clientID}
}

// follow opens the authorization URL like a browser: the IdP approves and redirects to the loopback listener.
func follow(url string) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}

func TestDeviceFlowPollsUntilApproved(t *testing.T) {
	f := authtest.New(t)
	f.Tune(func(i *authtest.Issuer) { i.DevicePending = 1 })
	var out bytes.Buffer
	e, err := login.Device(context.Background(), params(f), &out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(e.AccessToken, "access-") || e.RefreshToken == "" || time.Until(e.Expiry) < 50*time.Minute {
		t.Fatalf("entry = %+v", e)
	}
	if !strings.Contains(out.String(), "ABCD-EFGH") || !strings.Contains(out.String(), "https://idp.example.com/device") {
		t.Fatalf("prompt = %q", out.String())
	}
	if strings.Contains(out.String(), e.AccessToken) || strings.Contains(out.String(), e.RefreshToken) {
		t.Fatal("prompt leaks a token")
	}
	if _, calls := f.Seen(); calls < 2 {
		t.Fatalf("device polls = %d, want the pending answer then success", calls)
	}
}

func TestBrowserFlowUsesPKCE(t *testing.T) {
	f := authtest.New(t)
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e, err := login.Browser(ctx, params(f), &out, follow)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(e.AccessToken, "access-") || e.RefreshToken == "" {
		t.Fatalf("entry = %+v", e)
	}
	if bad, _ := f.Seen(); bad {
		t.Fatal("code exchanged with a verifier that does not match the S256 challenge")
	}
	if !strings.Contains(out.String(), f.URL+"/auth?") {
		t.Fatalf("auth URL not printed: %q", out.String())
	}
}

func TestBrowserFlowRejectsForgedState(t *testing.T) {
	f := authtest.New(t)
	f.Tune(func(i *authtest.Issuer) { i.ForgeState = true })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := login.Browser(ctx, params(f), io.Discard, follow)
	if err == nil || !strings.Contains(err.Error(), "state") {
		t.Fatalf("err = %v, want a state mismatch", err)
	}
}

func TestBrowserFlowStopsWhenContextEnds(t *testing.T) {
	f := authtest.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := login.Browser(ctx, params(f), io.Discard, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestCacheIsPrivateAndPerRemote(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg", "any-rag", "tokens.json")
	c := login.NewCache(path)
	if err := c.Save(remote, login.Entry{AccessToken: "one"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Save("https://other.example.com", login.Entry{AccessToken: "two"}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		for p, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
			st, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if st.Mode().Perm() != want {
				t.Errorf("%s mode = %o, want %o", p, st.Mode().Perm(), want)
			}
		}
	}
	for r, want := range map[string]string{remote + "/": "one", "https://other.example.com": "two"} {
		e, ok, err := c.Load(r)
		if err != nil || !ok || e.AccessToken != want {
			t.Errorf("Load(%s) = %+v %v %v, want %s", r, e, ok, err, want)
		}
	}
	if _, ok, _ := c.Load("https://third.example.com"); ok {
		t.Error("a remote that never logged in has an entry")
	}
	if gone, err := c.Delete(remote); err != nil || !gone {
		t.Fatalf("Delete = %v %v", gone, err)
	}
	if _, ok, _ := c.Load(remote); ok {
		t.Error("entry survives Delete")
	}
	if _, ok, _ := c.Load("https://other.example.com"); !ok {
		t.Error("Delete removed another remote")
	}
	if gone, _ := c.Delete(remote); gone {
		t.Error("second Delete reports a removal")
	}
}

func TestTokenRefreshesWhenExpired(t *testing.T) {
	f := authtest.New(t)
	f.Tune(func(i *authtest.Issuer) { i.RotateRefresh = true })
	first, err := login.Device(context.Background(), params(f), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	c := login.NewCache(filepath.Join(t.TempDir(), "tokens.json"))
	fresh := first
	if err := c.Save(remote, fresh); err != nil {
		t.Fatal(err)
	}
	got, err := login.Token(context.Background(), c, remote, params(f))
	if err != nil || got != first.AccessToken {
		t.Fatalf("valid token: %q %v", got, err)
	}
	stale := first
	stale.Expiry = time.Now().Add(-time.Minute)
	if err := c.Save(remote, stale); err != nil {
		t.Fatal(err)
	}
	got, err = login.Token(context.Background(), c, remote, params(f))
	if err != nil || got == "" || got == first.AccessToken {
		t.Fatalf("refreshed token: %q %v", got, err)
	}
	e, _, _ := c.Load(remote)
	if e.AccessToken != got || e.RefreshToken == first.RefreshToken || time.Until(e.Expiry) < 50*time.Minute {
		t.Fatalf("cache not updated with the rotated credential: %+v", e)
	}
}

func TestTokenNeedsLoginWhenRefreshImpossible(t *testing.T) {
	f := authtest.New(t)
	e, err := login.Device(context.Background(), params(f), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	e.Expiry = time.Now().Add(-time.Minute)
	c := login.NewCache(filepath.Join(t.TempDir(), "tokens.json"))
	if err := c.Save(remote, e); err != nil {
		t.Fatal(err)
	}
	f.RevokeRefresh()
	if _, err := login.Token(context.Background(), c, remote, params(f)); !errors.Is(err, login.ErrLoginRequired) {
		t.Fatalf("revoked refresh token: err = %v", err)
	}
	if err := c.Save(remote, login.Entry{AccessToken: "x", Expiry: e.Expiry}); err != nil {
		t.Fatal(err)
	}
	if _, err := login.Token(context.Background(), c, remote, params(f)); !errors.Is(err, login.ErrLoginRequired) {
		t.Fatalf("no refresh token: err = %v", err)
	}
}

func TestTokenEmptyWhenNotLoggedIn(t *testing.T) {
	c := login.NewCache(filepath.Join(t.TempDir(), "tokens.json"))
	got, err := login.Token(context.Background(), c, remote, login.Params{})
	if err != nil || got != "" {
		t.Fatalf("got %q %v", got, err)
	}
}
