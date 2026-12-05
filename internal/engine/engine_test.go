package engine_test

import (
	"errors"
	"testing"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/models"
	"github.com/szymonrychu/any-rag/internal/rag"
)

func TestLocalPrincipalComesFromConfig(t *testing.T) {
	cases := []struct {
		name             string
		groups, admins   []string
		allGroups, admin bool
	}{
		{"default wildcard matches every rule", nil, nil, true, false},
		{"admin group resolves to admin", []string{"ops"}, []string{"ops"}, false, true},
		{"plain groups", []string{"eng"}, nil, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			if tc.groups != nil {
				cfg.Local.Principal.Groups = tc.groups
			}
			cfg.Access.Admins = tc.admins
			e, err := engine.New(&cfg)
			if err != nil {
				t.Fatal(err)
			}
			p := e.LocalPrincipal()
			if p.AllGroups != tc.allGroups || p.Admin != tc.admin || p.TenantID != rag.TenantID(cfg.Tenancy.DefaultTenant) || p.Subject != "local" {
				t.Fatalf("local principal = %+v", p)
			}
		})
	}
}

func TestLocalEmbedderIsBuiltFromConfig(t *testing.T) {
	cfg := config.Default()
	cfg.Models.CacheDir = t.TempDir()
	cfg.Embedders = map[string]config.Embedder{"mini": {Kind: config.EmbedderKindLocal, Model: models.MiniLM.Repo}}
	e, err := engine.New(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	emb, ok := e.Embedder("mini")
	if !ok || emb.Space().Dims != models.MiniLM.Dims {
		t.Fatalf("embedder mini = %v, %v; want the local MiniLM", emb, ok)
	}

	cfg.Embedders["mini"] = config.Embedder{Kind: config.EmbedderKindLocal, Model: models.MiniLM.Repo, Dimensions: 512}
	if _, err := engine.New(&cfg); !errors.Is(err, config.ErrInvalid) {
		t.Fatalf("dimensions mismatch: %v, want config.ErrInvalid", err)
	}
}
