package cli

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// openService picks the target of a data command: the remote client when
// remote.url is set, else the local engine.
func openService(cmd *cobra.Command) (rag.Service, rag.Principal, func() error, error) {
	cfg, err := loadConfig(cmd)
	if err != nil {
		return nil, rag.Principal{}, nil, err
	}
	return openWith(cmd, cfg)
}

func openWith(cmd *cobra.Command, cfg *config.Config) (rag.Service, rag.Principal, func() error, error) {
	deps, _ := cmd.Context().Value(depsKey{}).(*rootDeps)
	if cfg.Remote.URL != "" {
		if deps == nil || deps.remote == nil {
			return nil, rag.Principal{}, nil, &ConfigError{Err: errors.New("remote.url is set but no remote client is available")}
		}
		svc, p, err := deps.remote(cfg)
		if errors.Is(err, config.ErrInvalid) {
			err = &ConfigError{Err: err}
		}
		tenant := localTenant(cmd)
		if t, ok := svc.(interface{ WithTenant(string) rag.Service }); ok && tenant != "" {
			svc = t.WithTenant(tenant)
		}
		return svc, p, func() error { return nil }, err
	}
	e, err := engine.New(cmd.Context(), cfg, deps.engineOpts...)
	if err != nil {
		return nil, rag.Principal{}, nil, err
	}
	return e, e.LocalPrincipal(), e.Close, nil
}

func newWhoamiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "whoami",
		Short: "Print the principal commands run as (subject, tenant, groups, admin)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			svc, p, closeFn, err := openWith(cmd, cfg)
			if err != nil {
				return err
			}
			defer func() { err = errors.Join(err, closeFn()) }()
			who, err := svc.Whoami(cmd.Context(), p)
			if err != nil {
				return err
			}
			out := struct {
				rag.Principal
				// Database is the local SQLite file; empty for a remote or postgres store.
				Database string `json:"database,omitempty"`
			}{Principal: who}
			if cfg.Remote.URL == "" && cfg.Database.Driver == "sqlite" {
				out.Database = strings.TrimPrefix(strings.SplitN(cfg.Database.URL, "?", 2)[0], "file:")
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(out)
		},
	}
}
