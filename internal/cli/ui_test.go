package cli_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
)

type remoteStub struct{ rag.Service }

func (remoteStub) ListCollections(context.Context, rag.Principal) ([]rag.Collection, error) {
	return []rag.Collection{{Name: "far-away"}}, nil
}

// runUntilListening runs the root command and returns the base URL once it listens.
func runUntilListening(t *testing.T, args []string, opts ...cli.RootOption) string {
	t.Helper()
	listening := make(chan net.Addr, 1)
	var logs syncBuf
	root := cli.NewRootCmd(append(opts, cli.WithOnListen(func(a net.Addr) { listening <- a }))...)
	root.SetErr(&logs)
	root.SetArgs(args)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("command returned %v after cancel", err)
			}
		case <-time.After(30 * time.Second):
			t.Error("command did not stop after cancel")
		}
	})
	select {
	case a := <-listening:
		return "http://" + a.String()
	case err := <-done:
		t.Fatalf("command returned %v before listening: %s", err, logs.String())
	case <-time.After(30 * time.Second):
		t.Fatalf("command never listened: %s", logs.String())
	}
	return ""
}

func fetch(t *testing.T, u string) (int, string) {
	t.Helper()
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestUIBrowsesTheRemoteWhenConfigured(t *testing.T) {
	base := runUntilListening(t,
		[]string{"ui", "--listen", "127.0.0.1:0", "--config", cfgFile(t, "remote:\n  url: https://rag.example.com\n")},
		cli.WithRemote(func(cfg *config.Config) (rag.Service, rag.Principal, error) {
			if cfg.Remote.URL != "https://rag.example.com" {
				t.Errorf("remote opener got url %q", cfg.Remote.URL)
			}
			return remoteStub{}, rag.Principal{Subject: "remote-user"}, nil
		}))
	code, body := fetch(t, base+"/collections")
	if code != http.StatusOK || !strings.Contains(body, "far-away") || !strings.Contains(body, "remote-user") {
		t.Fatalf("ui = %d %s, want the remote's collection", code, body)
	}
}

// With the real remote client (no stub), ui lists what a serve instance holds.
func TestUIBrowsesAServeInstanceThroughTheRealClient(t *testing.T) {
	remote, _, _ := startServe(t, serveCfg, "127.0.0.1:0")
	base := runUntilListening(t,
		[]string{"ui", "--listen", "127.0.0.1:0", "--config", cfgFile(t, "remote:\n  url: "+remote+"\n")},
		cli.WithEngineOptions(engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) {
			t.Error("ui opened a local engine although remote.url is set")
			return constEmbedder{}, nil
		})))
	code, body := fetch(t, base+"/collections")
	if code != http.StatusOK || !strings.Contains(body, "docs") {
		t.Fatalf("ui = %d %s, want the remote's collection docs", code, body)
	}
}

func TestUIRefusesNonLoopbackWithoutInsecure(t *testing.T) {
	_, err := runCLI(t, "ui", "--listen", "0.0.0.0:0", "--config", cfgFile(t, "log:\n  level: info\n"))
	if got := cli.ExitCode(err); got != cli.ExitConfig {
		t.Fatalf("exit code = %d (err %v), want %d", got, err, cli.ExitConfig)
	}
}

// serve mounts the UI (role ui) next to the API, and a role list without ui
// leaves "/" unclaimed.
func TestServeMountsUIByRole(t *testing.T) {
	cfg := "embedders:\n  e: {kind: local, model: m}\ncollections:\n  - {name: docs, embedder: e}\n"
	for roles, wantUI := range map[string]bool{"api,ui": true, "api": false} {
		t.Run(roles, func(t *testing.T) {
			base := runUntilListening(t,
				[]string{"serve", "--listen", "127.0.0.1:0", "--config", cfgFile(t, cfg+"server:\n  roles: ["+roles+"]\n"),
					"--database-url", "file:" + filepath.Join(t.TempDir(), "a.db")},
				cli.WithEngineOptions(engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) { return constEmbedder{}, nil })))
			code, body := fetch(t, base+"/collections")
			if wantUI && (code != http.StatusOK || !strings.Contains(body, "docs")) {
				t.Fatalf("/collections = %d %s, want the UI page", code, body)
			}
			if !wantUI && code != http.StatusNotFound {
				t.Fatalf("/collections = %d, want 404 without the ui role", code)
			}
			if code, _ := fetch(t, base+"/api/v1/collections"); code != http.StatusOK {
				t.Fatalf("api = %d, want 200", code)
			}
		})
	}
}

func TestUIAllowsNonLoopbackWithInsecure(t *testing.T) {
	base := runUntilListening(t,
		[]string{"ui", "--listen", "0.0.0.0:0", "--insecure", "--config", cfgFile(t, "remote:\n  url: https://rag.example.com\n")},
		cli.WithRemote(func(*config.Config) (rag.Service, rag.Principal, error) {
			return remoteStub{}, rag.Principal{Subject: "u"}, nil
		}))
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(base, "http://"))
	if code, _ := fetch(t, "http://127.0.0.1:"+port+"/collections"); code != http.StatusOK {
		t.Fatalf("ui --insecure on 0.0.0.0 = %d, want 200", code)
	}
}
