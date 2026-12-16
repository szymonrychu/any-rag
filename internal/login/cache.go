// Package login obtains, caches and refreshes the bearer token the CLI sends
// to a remote instance: device authorization grant, loopback redirect with
// PKCE, and a per-remote token cache. Tokens are never logged or printed.
package login

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/szymonrychu/any-rag/internal/config"
)

// Entry is the cached credential of one remote.
type Entry struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitzero"`
	// Issuer minted the refresh token; it is never sent to another issuer.
	Issuer string `json:"issuer,omitempty"`
}

// Cache is the token file, keyed by remote URL.
type Cache struct{ path string }

// NewCache returns the cache stored at path.
func NewCache(path string) *Cache { return &Cache{path: path} }

// DefaultCache is <config.UserDir>/any-rag/tokens.json.
func DefaultCache() (*Cache, error) {
	dir, err := config.UserDir()
	if err != nil {
		return nil, fmt.Errorf("token cache: %w", err)
	}
	return NewCache(filepath.Join(dir, "any-rag", "tokens.json")), nil
}

// trimURL is the canonical form of a remote or issuer URL (no trailing slash).
func trimURL(u string) string { return strings.TrimRight(u, "/") }

// tighten makes the token file 0600 and its directory 0700 when they exist
// and are looser (a no-op on Windows, where modes carry no meaning).
func (c *Cache) tighten() error {
	for p, want := range map[string]fs.FileMode{filepath.Dir(c.path): 0o700, c.path: 0o600} {
		st, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("token cache: %w", err)
		}
		if st.Mode().Perm()&^want != 0 {
			if err := os.Chmod(p, want); err != nil {
				return fmt.Errorf("token cache: %w", err)
			}
		}
	}
	return nil
}

func (c *Cache) read() (map[string]Entry, error) {
	if err := c.tighten(); err != nil {
		return nil, err
	}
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
	e, ok := m[trimURL(remote)]
	return e, ok, nil
}

// lockWait bounds how long Save, Delete and Lock wait for another process.
const lockWait = 30 * time.Second

// Lock takes the lock file next to the cache and returns its release. Every
// read-modify-write of the file happens under it, so a refresh of one remote
// never loses the entry of another. The wait ends with ctx or lockWait.
func (c *Cache) Lock(ctx context.Context) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return nil, fmt.Errorf("token cache: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	l := flock.New(c.path + ".lock")
	if _, err := l.TryLockContext(ctx, 25*time.Millisecond); err != nil {
		return nil, fmt.Errorf("token cache: waiting for the lock: %w", err)
	}
	return func() { _ = l.Unlock() }, nil
}

func (c *Cache) locked(f func() error) error {
	unlock, err := c.Lock(context.Background())
	if err != nil {
		return err
	}
	defer unlock()
	return f()
}

// Save stores the entry of remote, replacing any earlier one. The file is
// 0600 in a 0700 directory and is replaced atomically.
func (c *Cache) Save(remote string, e Entry) error {
	return c.locked(func() error { return c.put(remote, e) })
}

// put is Save for a caller that holds the lock.
func (c *Cache) put(remote string, e Entry) error {
	m, err := c.read()
	if err != nil {
		return err
	}
	m[trimURL(remote)] = e
	return c.write(m)
}

// Delete removes the entry of remote and reports whether there was one.
func (c *Cache) Delete(remote string) (gone bool, err error) {
	err = c.locked(func() (err error) { gone, err = c.remove(remote); return })
	return gone, err
}

// remove is Delete for a caller that holds the lock.
func (c *Cache) remove(remote string) (bool, error) {
	m, err := c.read()
	if err != nil {
		return false, err
	}
	if _, ok := m[trimURL(remote)]; !ok {
		return false, nil
	}
	delete(m, trimURL(remote))
	return true, c.write(m)
}

func (c *Cache) write(m map[string]Entry) error {
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("token cache: %w", err)
	}
	if err := c.tighten(); err != nil {
		return err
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
