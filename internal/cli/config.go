package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/docs/reference"
	"github.com/szymonrychu/any-rag/internal/config"
)

// addConfigFlags registers the global flags that feed config.Load.
func addConfigFlags(root *cobra.Command) {
	f := root.PersistentFlags()
	f.String("config", "", "path to the config file (default: $ANY_RAG_CONFIG, ./any-rag.yaml, user config dir)")
	f.String("log-level", "", "log level: debug, info, warn, error")
	f.String("log-format", "", "log format: text or json")
	f.String("database-url", "", "database URL")
	f.String("tenant", "", "local tenant: the tenant of the local principal and, with sqlite, its own database file (ANY_RAG_TENANT wins over this flag)")
}

// localTenant is the tenant set by ANY_RAG_TENANT or --tenant; "" when unset.
func localTenant(cmd *cobra.Command) string {
	flag, _ := cmd.Flags().GetString("tenant")
	return config.ResolveTenant(flag)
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
	cfg, ignored, err := config.Load(config.Options{Path: path, Flags: flags, Tenant: localTenant(cmd)})
	if err != nil {
		return nil, &ConfigError{Err: err}
	}
	logger := NewLogger(cmd.ErrOrStderr(), cfg.Log.Level, cfg.Log.Format)
	for _, name := range ignored {
		logger.Warn("ignoring ENV variable: config keys need a __ nesting separator, e.g. ANY_RAG_LOG__LEVEL", "name", name)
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
	}, &cobra.Command{
		Use:   "schema",
		Short: "Print the JSON Schema of the configuration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := cmd.OutOrStdout().Write(reference.ConfigSchema)
			return err
		},
	})
	return cmd
}
