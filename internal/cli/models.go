package cli

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

func newModelsCmd(deps *rootDeps) *cobra.Command {
	cmd := &cobra.Command{Use: "models", Short: "Manage the local embedding model cache"}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List known local models and whether they are cached",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(w, "MODEL\tREVISION\tSTATUS\tPATH")
			for _, s := range deps.modelManager(cfg.Models.CacheDir).List() {
				state := "missing"
				if s.Pulled {
					state = "pulled"
				}
				_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.Repo, s.Revision, state, s.Dir)
			}
			return w.Flush()
		},
	}, &cobra.Command{
		Use:   "pull [model...]",
		Short: "Download models into the cache, verified against their pinned SHA-256 (all known models when none is named)",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			mgr := deps.modelManager(cfg.Models.CacheDir)
			if len(args) == 0 {
				for _, s := range mgr.List() {
					args = append(args, s.Repo)
				}
			}
			for _, name := range args {
				if _, ok := mgr.Lookup(name); !ok {
					return &UsageError{Err: fmt.Errorf("unknown model %q (see: any-rag models list)", name)}
				}
			}
			for _, name := range args {
				if err := mgr.Pull(cmd.Context(), name); err != nil {
					return err
				}
				dir, _ := mgr.Dir(name)
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "pulled %s to %s\n", name, dir)
			}
			return nil
		},
	})
	return cmd
}
