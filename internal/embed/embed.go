// Package embed defines the Embedder interface, the embedding-space identity
// and the registry built from config. Implementations: openai (this package)
// and local (added separately).
package embed

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/szymonrychu/any-rag/internal/config"
)

// Space is the identity of an embedding space. Vectors are comparable only
// within one space, so every field that changes the vectors is part of the key.
type Space struct {
	Provider    string
	Model       string
	Revision    string
	Dims        int
	Normalised  bool
	DocPrefix   string
	QueryPrefix string
	// ExtraHash is the canonical hash of extra_body, which can change vectors.
	ExtraHash string
}

// Key is the stable sha256 hex identity of the space. Fields are length
// prefixed so no byte can migrate between neighbours without changing the key.
func (s Space) Key() string {
	h := sha256.New()
	str := func(v string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(v)))
		h.Write(n[:])
		h.Write([]byte(v))
	}
	str(s.Provider)
	str(s.Model)
	str(s.Revision)
	str(fmt.Sprint(s.Dims))
	str(fmt.Sprint(s.Normalised))
	str(s.DocPrefix)
	str(s.QueryPrefix)
	str(s.ExtraHash)
	return hex.EncodeToString(h.Sum(nil))
}

// Embedder turns texts into vectors of one space. Prefixes and normalisation
// are applied inside, so callers pass raw text.
type Embedder interface {
	Space() Space
	// MaxTokens is the per-text token limit used to split windows (0: unknown).
	MaxTokens() int
	EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error)
	EmbedQuery(ctx context.Context, text string) ([]float32, error)
}

// Registry resolves embedders by their config name.
type Registry struct {
	byName map[string]Embedder
}

// RegistryOption customises NewRegistry.
type RegistryOption func(*registryOpts)

type registryOpts struct {
	local func(config.Embedder) (Embedder, error)
	http  []OpenAIOption
}

// WithLocal supplies the factory for kind "local" embedders.
func WithLocal(f func(config.Embedder) (Embedder, error)) RegistryOption {
	return func(o *registryOpts) { o.local = f }
}

// WithOpenAIOptions passes options to every openai embedder.
func WithOpenAIOptions(opts ...OpenAIOption) RegistryOption {
	return func(o *registryOpts) { o.http = append(o.http, opts...) }
}

// NewRegistry builds one embedder per config entry.
func NewRegistry(cfgs map[string]config.Embedder, opts ...RegistryOption) (*Registry, error) {
	var o registryOpts
	for _, f := range opts {
		f(&o)
	}
	names := make([]string, 0, len(cfgs))
	for n := range cfgs {
		names = append(names, n)
	}
	sort.Strings(names)
	r := &Registry{byName: make(map[string]Embedder, len(cfgs))}
	for _, n := range names {
		c := cfgs[n]
		var e Embedder
		var err error
		switch c.Kind {
		case config.EmbedderKindOpenAI:
			e, err = NewOpenAI(c, o.http...)
		case config.EmbedderKindLocal:
			if o.local == nil {
				err = fmt.Errorf("local embedder is not available in this build")
			} else {
				e, err = o.local(c)
			}
		default:
			err = fmt.Errorf("unknown kind %q", c.Kind)
		}
		if err != nil {
			return nil, fmt.Errorf("embedder %q: %w", n, err)
		}
		r.byName[n] = e
	}
	return r, nil
}

// Get returns the embedder configured under name.
func (r *Registry) Get(name string) (Embedder, bool) {
	e, ok := r.byName[name]
	return e, ok
}
