package engine

import (
	"fmt"

	"github.com/szymonrychu/any-rag/internal/access"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/embed/local"
	"github.com/szymonrychu/any-rag/internal/models"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// Engine holds what every local operation needs. The rag.Service methods and
// the store arrive with the ingest milestone (M15).
type Engine struct {
	embedders *embed.Registry
	principal rag.Principal
}

// New builds the engine from validated config: access rules, the local
// principal (access.LocalPrincipal, the only source of AllGroups, resolved
// against the admin groups) and every configured embedder, the local kind
// through local.New on the models.cache_dir cache. Config problems wrap
// config.ErrInvalid.
func New(cfg *config.Config) (*Engine, error) {
	rules, err := access.New(cfg.Access)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", config.ErrInvalid, err)
	}
	reg, err := embed.NewRegistry(cfg.Embedders, embed.WithLocal(local.Factory(models.NewManager(cfg.Models.CacheDir))))
	if err != nil {
		return nil, err
	}
	p := rules.Resolve(access.LocalPrincipal(cfg.Local.Principal, rag.TenantID(cfg.Tenancy.DefaultTenant)))
	return &Engine{embedders: reg, principal: p}, nil
}

// LocalPrincipal is the identity of local, unauthenticated commands.
func (e *Engine) LocalPrincipal() rag.Principal { return e.principal }

// Embedder returns the embedder configured under name.
func (e *Engine) Embedder(name string) (embed.Embedder, bool) { return e.embedders.Get(name) }
