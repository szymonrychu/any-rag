package cli

import (
	"encoding/json"
	"errors"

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
	if cfg.Remote.URL != "" {
		deps, _ := cmd.Context().Value(depsKey{}).(*rootDeps)
		if deps == nil || deps.remote == nil {
			return nil, rag.Principal{}, nil, &ConfigError{Err: errors.New("remote.url is set but no remote client is available")}
		}
		svc, p, err := deps.remote(cfg)
		if errors.Is(err, config.ErrInvalid) {
			err = &ConfigError{Err: err}
		}
		return svc, p, func() error { return nil }, err
	}
	e, err := engine.New(cmd.Context(), cfg)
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
			svc, p, closeFn, err := openService(cmd)
			if err != nil {
				return err
			}
			defer func() { err = errors.Join(err, closeFn()) }()
			who, err := svc.Whoami(cmd.Context(), p)
			if err != nil {
				return err
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(who)
		},
	}
}
