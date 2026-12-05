package cli

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/szymonrychu/any-rag/internal/models"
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
				args = mgr.Repos()
			}
			pull := make([]models.Model, 0, len(args))
			for _, name := range args {
				m, ok := mgr.Lookup(name)
				if !ok {
					return &UsageError{Err: fmt.Errorf("unknown model %q (see: any-rag models list)", name)}
				}
				pull = append(pull, m)
			}
			for _, m := range pull {
				if err := mgr.Pull(cmd.Context(), m.Repo); err != nil {
					return err
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "pulled %s to %s\n", m.Repo, mgr.Dir(m))
			}
			return nil
		},
	})
	return cmd
}
