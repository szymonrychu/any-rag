package cli

import (
	"fmt"
	"log/slog"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/config"
)

// addConfigFlags registers the global flags that feed config.Load.
func addConfigFlags(root *cobra.Command) {
	f := root.PersistentFlags()
	f.String("config", "", "path to the config file (default: $ANY_RAG_CONFIG, ./any-rag.yaml, user config dir)")
	f.String("log-level", "", "log level: debug, info, warn, error")
	f.String("log-format", "", "log format: text or json")
	f.String("database-url", "", "database URL")
}

// loadConfig builds the effective config from flags, ENV and file; failures are ConfigErrors.
func loadConfig(cmd *cobra.Command) (*config.Config, error) {
	flags := map[string]string{}
	path, _ := cmd.Flags().GetString("config")
	for name := range config.FlagKeys {
		if f := cmd.Flags().Lookup(name); f != nil && f.Changed {
			flags[name] = f.Value.String()
		}
	}
	cfg, err := config.Load(config.Options{
		Path:  path,
		Flags: flags,
		NewLogger: func(l config.Log) *slog.Logger {
			return NewLogger(cmd.ErrOrStderr(), l.Level, l.Format)
		},
	})
	if err != nil {
		return nil, &ConfigError{Err: err}
	}
	return cfg, nil
}

func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Inspect the effective configuration"}
	cmd.AddCommand(&cobra.Command{
		Use:   "validate",
		Short: "Load and validate the configuration (exit 78 when invalid)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := loadConfig(cmd); err != nil {
				return err
			}
			_, err := fmt.Fprintln(cmd.OutOrStdout(), "config ok")
			return err
		},
	}, &cobra.Command{
		Use:   "show",
		Short: "Print the effective configuration with secrets redacted",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			_, err = fmt.Fprint(cmd.OutOrStdout(), cfg.Redacted().String())
			return err
		},
	})
	return cmd
}
