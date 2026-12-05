// Package models manages the local embedding model cache: a small catalog of
// models pinned by repository, revision and per-file SHA-256, downloaded on
// first use or by "models pull". A file whose checksum differs from the pin is
// refused and never reaches the cache.
package models

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// File is one pinned model file, relative to the repository root.
type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Model is a pinned model: the revision and every file checksum are part of
// the pin, so the bytes loaded are the bytes reviewed.
type Model struct {
	Repo      string
	Revision  string
	Dims      int
	MaxTokens int
	// OnnxFile is the path (within Files) of the ONNX graph to load.
	OnnxFile string
	Files    []File
}

// DefaultBaseURL is the host files are fetched from.
const DefaultBaseURL = "https://huggingface.co"

// checksumData holds the pinned SHA-256 of every catalog file, by repository.
// These are public model checksums, kept in one data file that .gitleaks.toml
// allowlists by exact path.
//
//go:embed checksums.json
var checksumData []byte

// mustChecksums returns the pinned files of repo. It runs at package init and
// panics when checksums.json is malformed or lacks the repo: that is a build
// defect (the file is embedded), so any test run catches it before release.
func mustChecksums(repo string) []File {
	var all map[string][]File
	if err := json.Unmarshal(checksumData, &all); err != nil || len(all[repo]) == 0 {
		panic("models: bad checksums.json for " + repo)
	}
	return all[repo]
}

// MiniLM is sentence-transformers/all-MiniLM-L6-v2 (Apache-2.0), fp32 ONNX.
// The quantised ONNX variants are about 6x slower on the pure-Go backend, so
// only the fp32 graph is pinned.
var MiniLM = Model{
	Repo:      "sentence-transformers/all-MiniLM-L6-v2",
	Revision:  "1110a243fdf4706b3f48f1d95db1a4f5529b4d41",
	Dims:      384,
	MaxTokens: 256,
	OnnxFile:  "onnx/model.onnx",
	Files:     mustChecksums("sentence-transformers/all-MiniLM-L6-v2"),
}

// Manager owns one cache directory.
type Manager struct {
	root    string
	baseURL string
	catalog []Model
	client  *http.Client
}

// Option customises NewManager.
type Option func(*Manager)

// WithBaseURL changes the download host.
func WithBaseURL(u string) Option { return func(m *Manager) { m.baseURL = strings.TrimRight(u, "/") } }

// WithCatalog replaces the built-in catalog.
func WithCatalog(ms ...Model) Option { return func(m *Manager) { m.catalog = ms } }

// WithHTTPClient replaces the download client.
func WithHTTPClient(c *http.Client) Option { return func(m *Manager) { m.client = c } }

// DefaultCacheDir is the cache directory used when models.cache_dir is empty.
func DefaultCacheDir() string {
	if d, err := os.UserCacheDir(); err == nil {
		return filepath.Join(d, "any-rag", "models")
	}
	return filepath.Join(os.TempDir(), "any-rag-models")
}

// NewManager caches under root (DefaultCacheDir when empty).
func NewManager(root string, opts ...Option) *Manager {
	if root == "" {
		root = DefaultCacheDir()
	}
	m := &Manager{root: root, baseURL: DefaultBaseURL, catalog: []Model{MiniLM}, client: &http.Client{Timeout: 30 * time.Minute}}
	for _, o := range opts {
		o(m)
	}
	return m
}

// Lookup finds a catalog entry by repository name.
func (m *Manager) Lookup(repo string) (Model, bool) {
	for _, c := range m.catalog {
		if c.Repo == repo {
			return c, true
		}
	}
	return Model{}, false
}

// Repos lists the repository names of the catalog.
func (m *Manager) Repos() []string {
	out := make([]string, 0, len(m.catalog))
	for _, c := range m.catalog {
		out = append(out, c.Repo)
	}
	return out
}

// Dir is the directory holding the model's files (it may not exist yet).
func (m *Manager) Dir(c Model) string {
	return filepath.Join(m.root, strings.ReplaceAll(c.Repo, "/", "_"), c.Revision)
}

// Status is one row of List.
type Status struct {
	Repo     string
	Revision string
	Dir      string
	Pulled   bool
}

// List reports every catalog model and whether its cache is complete and verified.
func (m *Manager) List() []Status {
	out := make([]Status, 0, len(m.catalog))
	for _, c := range m.catalog {
		out = append(out, Status{Repo: c.Repo, Revision: c.Revision, Dir: m.Dir(c), Pulled: m.Ready(c.Repo)})
	}
	return out
}

// Ready reports whether every pinned file is present with the pinned checksum.
func (m *Manager) Ready(repo string) bool {
	c, ok := m.Lookup(repo)
	if !ok {
		return false
	}
	dir := m.Dir(c)
	for _, f := range c.Files {
		if !fileMatches(filepath.Join(dir, filepath.FromSlash(f.Path)), f.SHA256) {
			return false
		}
	}
	return true
}

// Pull downloads the files that are missing or corrupted, verifying each
// against its pinned SHA-256 before it enters the cache. Files already
// verified are not fetched, so a complete cache needs no network.
func (m *Manager) Pull(ctx context.Context, repo string) error {
	c, ok := m.Lookup(repo)
	if !ok {
		return fmt.Errorf("unknown model %q", repo)
	}
	dir := m.Dir(c)
	for _, f := range c.Files {
		dst := filepath.Join(dir, filepath.FromSlash(f.Path))
		if fileMatches(dst, f.SHA256) {
			continue
		}
		if err := m.fetch(ctx, c, f, dst); err != nil {
			return fmt.Errorf("model %s: %w", repo, err)
		}
	}
	return nil
}

// fetch downloads to a temporary file next to dst, checks the hash and only
// then renames, so a refused download leaves nothing behind.
func (m *Manager) fetch(ctx context.Context, c Model, f File, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/%s/resolve/%s/%s", m.baseURL, c.Repo, c.Revision, f.Path), http.NoBody)
	if err != nil {
		return err
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", f.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: server returned status %d", f.Path, resp.StatusCode)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".download-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("download %s: %w", f.Path, err)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != f.SHA256 {
		return fmt.Errorf("checksum mismatch for %s: got %s, pinned %s", f.Path, got, f.SHA256)
	}
	return os.Rename(tmp.Name(), dst)
}

func fileMatches(path, want string) bool {
	fh, err := os.Open(path) //nolint:gosec // path is built from the pinned catalog
	if err != nil {
		return false
	}
	defer func() { _ = fh.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, fh); err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == want
}
