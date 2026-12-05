package models_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/szymonrychu/any-rag/internal/models"
)

const rev = "abc123"

var fixtures = map[string]string{
	"config.json":     `{"a":1}`,
	"onnx/model.onnx": "not really an onnx file",
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func fixtureModel() models.Model {
	m := models.Model{Repo: "org/tiny", Revision: rev, Dims: 2, MaxTokens: 8, OnnxFile: "onnx/model.onnx"}
	for _, p := range []string{"config.json", "onnx/model.onnx"} {
		m.Files = append(m.Files, models.File{Path: p, SHA256: sum(fixtures[p])})
	}
	return m
}

// server serves the fixtures under /org/tiny/resolve/<rev>/<path> and counts requests.
func server(t *testing.T, tamper map[string]string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		path, ok := strings.CutPrefix(r.URL.Path, "/org/tiny/resolve/"+rev+"/")
		body, found := fixtures[path]
		if t, bad := tamper[path]; bad {
			body, found = t, true
		}
		if !ok || !found {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func manager(t *testing.T, base string) *models.Manager {
	t.Helper()
	return models.NewManager(t.TempDir(), models.WithBaseURL(base), models.WithCatalog(fixtureModel()))
}

func TestPullDownloadsVerifiedFilesThenIsOffline(t *testing.T) {
	srv, hits := server(t, nil)
	m := manager(t, srv.URL)
	if m.Ready("org/tiny") {
		t.Fatal("ready before pull")
	}
	if err := m.Pull(context.Background(), "org/tiny"); err != nil {
		t.Fatal(err)
	}
	if !m.Ready("org/tiny") {
		t.Fatal("not ready after pull")
	}
	dir, err := m.Dir("org/tiny")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "onnx", "model.onnx"))
	if err != nil || string(got) != fixtures["onnx/model.onnx"] {
		t.Fatalf("model file = %q, %v", got, err)
	}
	before := hits.Load()
	srv.Close()
	if err := m.Pull(context.Background(), "org/tiny"); err != nil {
		t.Fatalf("second pull must not need the network: %v", err)
	}
	if hits.Load() != before {
		t.Fatal("second pull hit the network")
	}
}

func TestPullRefusesChecksumMismatchAndKeepsNothing(t *testing.T) {
	srv, _ := server(t, map[string]string{"onnx/model.onnx": "tampered"})
	m := manager(t, srv.URL)
	err := m.Pull(context.Background(), "org/tiny")
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v, want checksum mismatch", err)
	}
	if m.Ready("org/tiny") {
		t.Fatal("ready after a refused download")
	}
	dir, _ := m.Dir("org/tiny")
	if _, err := os.Stat(filepath.Join(dir, "onnx", "model.onnx")); !os.IsNotExist(err) {
		t.Fatalf("tampered file left on disk: %v", err)
	}
}

func TestPullRepairsCorruptedCacheFile(t *testing.T) {
	srv, _ := server(t, nil)
	m := manager(t, srv.URL)
	if err := m.Pull(context.Background(), "org/tiny"); err != nil {
		t.Fatal(err)
	}
	dir, _ := m.Dir("org/tiny")
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m.Ready("org/tiny") {
		t.Fatal("corrupted cache reported ready")
	}
	if err := m.Pull(context.Background(), "org/tiny"); err != nil {
		t.Fatal(err)
	}
	if !m.Ready("org/tiny") {
		t.Fatal("pull did not repair the cache")
	}
}

func TestUnknownModelIsRefused(t *testing.T) {
	m := manager(t, "http://example.com")
	if err := m.Pull(context.Background(), "org/other"); err == nil {
		t.Fatal("unknown model must be refused")
	}
}

func TestListReportsStatus(t *testing.T) {
	srv, _ := server(t, nil)
	m := manager(t, srv.URL)
	st := m.List()
	if len(st) != 1 || st[0].Repo != "org/tiny" || st[0].Revision != rev || st[0].Pulled {
		t.Fatalf("list before pull = %+v", st)
	}
	if err := m.Pull(context.Background(), "org/tiny"); err != nil {
		t.Fatal(err)
	}
	if st = m.List(); !st[0].Pulled {
		t.Fatalf("list after pull = %+v", st)
	}
}

func TestDefaultCatalogPinsMiniLM(t *testing.T) {
	m := models.NewManager(t.TempDir())
	st := m.List()
	if len(st) == 0 || st[0].Repo != "sentence-transformers/all-MiniLM-L6-v2" || len(st[0].Revision) != 40 {
		t.Fatalf("default catalog = %+v", st)
	}
}
