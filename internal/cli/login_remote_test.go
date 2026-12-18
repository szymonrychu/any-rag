package cli_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/client"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/login"
	"github.com/szymonrychu/any-rag/internal/login/logintest"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// remoteSvc is the service behind the remote of these tests.
type remoteSvc struct{ rag.Service }

func (remoteSvc) Whoami(ctx context.Context, _ rag.Principal) (rag.Principal, error) {
	return rag.Principal{Subject: "alice", TenantID: "default"}, nil
}
func (remoteSvc) MetaFields(ctx context.Context, _ rag.Principal) ([]rag.MetaField, error) {
	return nil, nil
}
func (remoteSvc) ListCollections(ctx context.Context, _ rag.Principal) ([]rag.Collection, error) {
	return nil, nil
}

// loggedInRemote serves the API behind the fake issuer's access tokens and
// holds the config and cache of a CLI that proxies to it with the cached
// login, on the issuer's fake clock.
type loggedInRemote struct {
	t     *testing.T
	cfg   string
	iss   *logintest.Issuer
	clock *logintest.Clock
	cache *login.Cache
	url   string
	opts  []cli.RootOption
}

func newLoggedInRemote(t *testing.T) *loggedInRemote {
	t.Helper()
	isolateUserConfig(t)
	clock := &logintest.Clock{}
	iss := logintest.New(t, clock)
	auth := func(r *http.Request) (rag.Principal, error) {
		if !iss.Valid(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
			return rag.Principal{}, rag.ErrUnauthenticated
		}
		return rag.Principal{Subject: "alice", TenantID: "default"}, nil
	}
	ts := httptest.NewServer(api.New(api.Options{Service: remoteSvc{}, Auth: auth}).Handler())
	t.Cleanup(ts.Close)
	cache, err := login.DefaultCache()
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Save(ts.URL, iss.Login()); err != nil {
		t.Fatal(err)
	}
	r := &loggedInRemote{t: t, iss: iss, clock: clock, cache: cache, url: ts.URL,
		cfg: cfgFile(t, "remote:\n  url: '"+ts.URL+"'\nauth:\n  oidc: {issuer: '"+iss.URL+"', client_id: test-client}\n")}
	r.opts = []cli.RootOption{cli.WithRemote(func(c *config.Config) (rag.Service, rag.Principal, error) {
		src := login.NewSource(cache, c.Remote.URL, iss.Params(), login.WithClock(clock.Now))
		svc, err := client.New(c.Remote.URL, "", client.WithLogin(src))
		return svc, rag.Principal{}, err
	})}
	return r
}

// run is one command line; it returns stdout, stderr and the error.
func (r *loggedInRemote) run(args ...string) (out, errText string, err error) {
	var o, e strings.Builder
	cmd := cli.NewRootCmd(r.opts...)
	cmd.SetOut(&o)
	cmd.SetErr(&e)
	cmd.SetArgs(append([]string{"--config", r.cfg}, args...))
	err = cmd.Execute()
	return o.String(), e.String(), err
}

// mcpClient talks JSON-RPC to a running `any-rag mcp` over pipes.
type mcpClient struct {
	t    *testing.T
	in   io.WriteCloser
	out  *bufio.Scanner
	id   int
	done chan error
}

func (r *loggedInRemote) startMCP() *mcpClient {
	r.t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	root := cli.NewRootCmd(r.opts...)
	root.SetIn(inR)
	root.SetOut(outW)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"--config", r.cfg, "mcp"})
	c := &mcpClient{t: r.t, in: inW, out: bufio.NewScanner(outR), done: make(chan error, 1)}
	c.out.Buffer(nil, 1<<20)
	go func() { c.done <- root.Execute(); _ = outW.Close() }()
	r.t.Cleanup(func() { _ = inW.Close() })
	c.call("initialize", `{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"0"}}`)
	c.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	return c
}

func (c *mcpClient) send(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, line+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

func (c *mcpClient) call(method, params string) json.RawMessage {
	c.t.Helper()
	c.id++
	c.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, c.id, method, params))
	if !c.out.Scan() {
		c.t.Fatalf("mcp ended before answering %s: %v", method, <-c.done)
	}
	var m struct {
		Result json.RawMessage `json:"result"`
		Error  *struct{ Message string }
	}
	if err := json.Unmarshal(c.out.Bytes(), &m); err != nil || m.Error != nil {
		c.t.Fatalf("%s: %s", method, c.out.Text())
	}
	return m.Result
}

// tool calls a tool and returns whether it failed and its text.
func (c *mcpClient) tool(name string) (failed bool, text string) {
	c.t.Helper()
	var res struct {
		IsError bool `json:"isError"`
		Content []struct{ Text string }
	}
	if err := json.Unmarshal(c.call("tools/call", `{"name":"`+name+`","arguments":{}}`), &res); err != nil || len(res.Content) == 0 {
		c.t.Fatalf("tool %s: %v %+v", name, err, res)
	}
	return res.IsError, res.Content[0].Text
}

func TestMCPOverStdioKeepsWorkingPastTokenExpiry(t *testing.T) {
	r := newLoggedInRemote(t)
	c := r.startMCP()
	for i := range 5 {
		if failed, text := c.tool("list_collections"); failed {
			t.Fatalf("call %d: %s", i, text)
		}
		r.clock.Advance(45 * time.Second)
	}
	if r.iss.Refreshes() < 4 {
		t.Fatalf("%d refreshes", r.iss.Refreshes())
	}
}

func TestMCPOverStdioStartsWithADeadLoginAndRecoversAfterANewOne(t *testing.T) {
	r := newLoggedInRemote(t)
	r.iss.SetEnded(true)
	r.clock.Advance(2 * time.Minute)
	c := r.startMCP()
	var list struct{ Tools []struct{ Name string } }
	if err := json.Unmarshal(c.call("tools/list", `{}`), &list); err != nil || len(list.Tools) < 10 {
		t.Fatalf("a dead login hid tools: %v %+v", err, list)
	}
	if failed, text := c.tool("list_collections"); !failed || text != "login required: run 'any-rag login'" {
		t.Fatalf("failed=%v %q", failed, text)
	}
	r.iss.SetEnded(false)
	if err := r.cache.Save(r.url, r.iss.Login()); err != nil {
		t.Fatal(err)
	}
	if failed, text := c.tool("list_collections"); failed {
		t.Fatalf("after a new login: %s", text)
	}
}

func TestCommandWithDeadLoginExitsWithRuntimeError(t *testing.T) {
	r := newLoggedInRemote(t)
	r.iss.SetEnded(true)
	r.clock.Advance(2 * time.Minute)
	_, _, err := r.run("whoami")
	if err == nil || err.Error() != "login required: run 'any-rag login'" || cli.ExitCode(err) != cli.ExitRuntime {
		t.Fatalf("err %v exit %d", err, cli.ExitCode(err))
	}
}

func TestLogoutRevokesTheRefreshTokenAtItsIssuerAndClearsTheCache(t *testing.T) {
	r := newLoggedInRemote(t)
	e, _, _ := r.cache.Load(r.url)
	out, errText, err := r.run("logout")
	if err != nil || !strings.Contains(out, "logged out of") || errText != "" {
		t.Fatalf("%q %q %v", out, errText, err)
	}
	if got := r.iss.Revoked(); len(got) != 1 || got[0] != e.RefreshToken {
		t.Fatalf("revoked %q, want %q", got, e.RefreshToken)
	}
	if f := r.iss.RevokeRequest(0); f["client_id"] != "test-client" || f["token_type_hint"] != "refresh_token" {
		t.Fatalf("revocation form %v", f)
	}
	if _, ok, _ := r.cache.Load(r.url); ok {
		t.Fatal("the entry is still cached")
	}
}

func TestLogoutStillClearsTheCacheWhenTheIssuerIsDown(t *testing.T) {
	r := newLoggedInRemote(t)
	r.iss.SetDown(true)
	out, errText, err := r.run("logout")
	if err != nil || !strings.Contains(out, "logged out of") || !strings.Contains(errText, "warning: could not revoke") {
		t.Fatalf("%q %q %v", out, errText, err)
	}
	if _, ok, _ := r.cache.Load(r.url); ok {
		t.Fatal("the entry is still cached")
	}
}

func TestLogoutNeverSendsTheRefreshTokenToAnotherIssuer(t *testing.T) {
	r := newLoggedInRemote(t)
	e, _, _ := r.cache.Load(r.url)
	e.Issuer = "https://other-idp.example.com"
	if err := r.cache.Save(r.url, e); err != nil {
		t.Fatal(err)
	}
	_, errText, err := r.run("logout")
	if err != nil || !strings.Contains(errText, "warning") || len(r.iss.Revoked()) != 0 {
		t.Fatalf("%q %v revoked %q", errText, err, r.iss.Revoked())
	}
	if _, ok, _ := r.cache.Load(r.url); ok {
		t.Fatal("the entry is still cached")
	}
}

// `any-rag ui` browses a remote with the cached login, per request: a dead
// login shows the page that says how to sign in, and a new login is picked up
// without a restart.
func TestUIWithADeadLoginSaysHowToSignInAndRecoversAfterANewOne(t *testing.T) {
	r := newLoggedInRemote(t)
	r.iss.SetEnded(true)
	r.clock.Advance(2 * time.Minute)
	base := runUntilListening(t, []string{"ui", "--listen", "127.0.0.1:0", "--config", r.cfg}, r.opts...)
	if code, body := fetch(t, base+"/collections"); code != http.StatusUnauthorized || !strings.Contains(body, "login required: run &#39;any-rag login&#39;") {
		t.Fatalf("ui with a dead login = %d %s", code, body)
	}
	r.iss.SetEnded(false)
	if err := r.cache.Save(r.url, r.iss.Login()); err != nil {
		t.Fatal(err)
	}
	if code, body := fetch(t, base+"/collections"); code != http.StatusOK {
		t.Fatalf("ui after a new login = %d %s", code, body)
	}
}
