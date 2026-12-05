// Package login obtains, caches and refreshes the bearer token the CLI sends
// to a remote instance: device authorization grant, loopback redirect with
// PKCE, and a per-remote token cache. Tokens are never logged or printed.
package login

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Entry is the cached credential of one remote.
type Entry struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitzero"`
}

// Cache is the token file, keyed by remote URL.
type Cache struct{ path string }

// NewCache returns the cache stored at path.
func NewCache(path string) *Cache { return &Cache{path: path} }

// DefaultCache is <user config dir>/any-rag/tokens.json.
func DefaultCache() (*Cache, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("token cache: %w", err)
	}
	return NewCache(filepath.Join(dir, "any-rag", "tokens.json")), nil
}

func key(remote string) string { return strings.TrimRight(remote, "/") }

func (c *Cache) read() (map[string]Entry, error) {
	b, err := os.ReadFile(c.path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]Entry{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("token cache: %w", err)
	}
	m := map[string]Entry{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("token cache %s is corrupt (delete it and log in again): %w", c.path, err)
	}
	return m, nil
}

// Load returns the entry of remote, if cached.
func (c *Cache) Load(remote string) (Entry, bool, error) {
	m, err := c.read()
	if err != nil {
		return Entry{}, false, err
	}
	e, ok := m[key(remote)]
	return e, ok, nil
}

// Save stores the entry of remote, replacing any earlier one. The file is
// 0600 in a 0700 directory and is replaced atomically.
func (c *Cache) Save(remote string, e Entry) error {
	m, err := c.read()
	if err != nil {
		return err
	}
	m[key(remote)] = e
	return c.write(m)
}

// Delete removes the entry of remote and reports whether there was one.
func (c *Cache) Delete(remote string) (bool, error) {
	m, err := c.read()
	if err != nil {
		return false, err
	}
	if _, ok := m[key(remote)]; !ok {
		return false, nil
	}
	delete(m, key(remote))
	return true, c.write(m)
}

func (c *Cache) write(m map[string]Entry) error {
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("token cache: %w", err)
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	// CreateTemp makes the file 0600, so the tokens are never readable by others.
	f, err := os.CreateTemp(dir, "tokens-*.tmp")
	if err != nil {
		return fmt.Errorf("token cache: %w", err)
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return fmt.Errorf("token cache: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("token cache: %w", err)
	}
	if err := os.Rename(f.Name(), c.path); err != nil {
		return fmt.Errorf("token cache: %w", err)
	}
	return nil
}
