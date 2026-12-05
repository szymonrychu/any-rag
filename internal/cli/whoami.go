package cli

import (
	"encoding/json"
	"errors"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// openService builds the local engine (the remote client arrives with M19).
func openService(cmd *cobra.Command) (rag.Service, rag.Principal, func() error, error) {
	cfg, err := loadConfig(cmd)
	if err != nil {
		return nil, rag.Principal{}, nil, err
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
