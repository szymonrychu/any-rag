package cli_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
)

func TestServeRefusesNonLoopbackWithoutAuth(t *testing.T) {
	for _, listen := range []string{"0.0.0.0:0", ":0", "[::]:0"} {
		t.Run(listen, func(t *testing.T) {
			_, err := runCLI(t, "serve", "--listen", listen, "--config", cfgFile(t, "log:\n  level: info\n"))
			if got := cli.ExitCode(err); got != cli.ExitConfig {
				t.Fatalf("exit code = %d (err %v), want %d", got, err, cli.ExitConfig)
			}
		})
	}
}

// An issuer must not unlock a public bind while no OIDC verification exists:
// serve would still authenticate everyone as the local principal.
func TestServeRefusesIssuerUntilOIDCIsWired(t *testing.T) {
	for _, listen := range []string{"0.0.0.0:0", "127.0.0.1:0"} {
		t.Run(listen, func(t *testing.T) {
			cfg := "auth:\n  oidc:\n    issuer: https://issuer.example.com\n"
			_, err := runCLI(t, "serve", "--listen", listen, "--config", cfgFile(t, cfg))
			if got := cli.ExitCode(err); got != cli.ExitConfig {
				t.Fatalf("exit code = %d (err %v), want %d", got, err, cli.ExitConfig)
			}
			if err == nil || !strings.Contains(err.Error(), "not available") {
				t.Fatalf("error %v does not say OIDC verification is not available", err)
			}
		})
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type constEmbedder struct{}

func (constEmbedder) Space() embed.Space { return embed.Space{Provider: "stub", Model: "m", Dims: 4} }
func (constEmbedder) MaxTokens() int     { return 64 }
func (constEmbedder) EmbedQuery(context.Context, string) ([]float32, error) {
	return []float32{1, 0, 0, 0}, nil
}

func (constEmbedder) EmbedDocuments(_ context.Context, ts []string) ([][]float32, error) {
	out := make([][]float32, len(ts))
	for i := range out {
		out[i] = []float32{1, 0, 0, 0}
	}
	return out, nil
}

// TestServeRunsAPIAndWorkerAndStopsOnCancel runs the real serve command: an
// upload over HTTP is embedded by the worker role, and cancelling the context
// shuts the command down cleanly.
func TestServeRunsAPIAndWorkerAndStopsOnCancel(t *testing.T) {
	var logs syncBuf
	listening := make(chan net.Addr, 1)
	root := cli.NewRootCmd(cli.WithOnListen(func(a net.Addr) { listening <- a }), cli.WithEngineOptions(engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) {
		return constEmbedder{}, nil
	})))
	root.SetErr(&logs)
	cfg := "embedders:\n  e: {kind: local, model: m}\ncollections:\n  - {name: docs, embedder: e}\n" +
		"access:\n  rules:\n    - {collection: '*', path: '**', read: [r], write: [w]}\n"
	root.SetArgs([]string{"serve", "--listen", "127.0.0.1:0", "--config", cfgFile(t, cfg),
		"--database-url", "file:" + filepath.Join(t.TempDir(), "a.db")})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()

	var base string
	select {
	case a := <-listening:
		base = "http://" + a.String()
	case err := <-done:
		t.Fatalf("serve returned %v before listening: %s", err, logs.String())
	case <-time.After(30 * time.Second):
		t.Fatalf("serve never listened: %s", logs.String())
	}
	resp, err := http.Post(base+"/api/v1/collections/docs/documents?path=a.md", "text/markdown", strings.NewReader("# A\n\nhello world\n"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("upload = %d, want 202", resp.StatusCode)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		r, err := http.Get(base + "/api/v1/collections/docs/documents/a.md")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if strings.Contains(string(b), `"status":"ready"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker never embedded the document: %s", b)
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v after cancel, want nil", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("serve did not stop after cancel; logs: %s", logs.String())
	}
}
