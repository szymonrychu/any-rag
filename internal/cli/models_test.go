package cli_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/models"
)

func modelsCLI(t *testing.T, cache, served string, args ...string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(served)) }))
	t.Cleanup(srv.Close)
	h := sha256.Sum256([]byte("fixture"))
	tiny := models.Model{Repo: "org/tiny", Revision: "r1", Files: []models.File{{Path: "m.onnx", SHA256: hex.EncodeToString(h[:])}}}
	var out bytes.Buffer
	root := cli.NewRootCmd(cli.WithModelManager(func(string) *models.Manager {
		return models.NewManager(cache, models.WithBaseURL(srv.URL), models.WithCatalog(tiny))
	}))
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append(args, "--config", cfgFile(t, "log:\n  level: info\n")))
	err := root.Execute()
	return out.String(), err
}

func TestModelsPullThenListShowsPulled(t *testing.T) {
	cache := t.TempDir()
	out, err := modelsCLI(t, cache, "fixture", "models", "list")
	if err != nil || !strings.Contains(out, "missing") {
		t.Fatalf("list before pull: %q %v", out, err)
	}
	out, err = modelsCLI(t, cache, "fixture", "models", "pull")
	if err != nil || !strings.Contains(out, "pulled org/tiny") {
		t.Fatalf("pull: %q %v", out, err)
	}
	out, err = modelsCLI(t, cache, "fixture", "models", "list")
	if err != nil || !strings.Contains(out, "org/tiny") || !strings.Contains(out, "pulled") || strings.Contains(out, "missing") {
		t.Fatalf("list: %q %v", out, err)
	}
}

func TestModelsPullRefusesChecksumMismatch(t *testing.T) {
	_, err := modelsCLI(t, t.TempDir(), "tampered", "models", "pull", "org/tiny")
	if err == nil || !strings.Contains(err.Error(), "checksum") || cli.ExitCode(err) != cli.ExitRuntime {
		t.Fatalf("err = %v", err)
	}
}

func TestModelsPullUnknownModelIsUsageError(t *testing.T) {
	_, err := modelsCLI(t, t.TempDir(), "fixture", "models", "pull", "org/nope")
	if cli.ExitCode(err) != cli.ExitUsage {
		t.Fatalf("err = %v, want usage", err)
	}
}
