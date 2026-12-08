package cli

import (
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/engine"
)

func newMigrateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Migrate the local database to the latest schema and exit",
		Long: `Open the configured local database (the SQLite file of the local tenant, or
Postgres), apply every pending migration and exit. Meant for init containers and
CI; startup migration is unchanged. Refused when remote.url is set.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			if cfg.Remote.URL != "" {
				return &ConfigError{Err: errors.New("migrate runs against the local database: unset remote.url")}
			}
			version, err := engine.Migrate(cmd.Context(), cfg.Database)
			if err != nil {
				return err
			}
			out := struct {
				Driver  string `json:"driver"`
				Version int64  `json:"version"`
			}{cfg.Database.Driver, version}
			return printResult(cmd, out, func(w io.Writer) error {
				_, err := fmt.Fprintf(w, "migrated %s to version %d\n", out.Driver, out.Version)
				return err
			})
		},
	}
	addOutputFlag(cmd)
	return cmd
}
