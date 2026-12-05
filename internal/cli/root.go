// Package cli holds the cobra command tree.
package cli

import (
	"errors"

	"github.com/spf13/cobra"
)

// Process exit codes.
const (
	ExitRuntime = 1
	ExitUsage   = 2
	ExitConfig  = 78
)

// ConfigError marks an error caused by invalid configuration (exit 78).
type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return e.Err.Error() }
func (e *ConfigError) Unwrap() error { return e.Err }

// UsageError marks an error caused by bad command-line usage (exit 2).
type UsageError struct{ Err error }

func (e *UsageError) Error() string { return e.Err.Error() }
func (e *UsageError) Unwrap() error { return e.Err }

// ExitCode maps an error to a process exit code; nil maps to 0.
func ExitCode(err error) int {
	var ce *ConfigError
	var ue *UsageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ce):
		return ExitConfig
	case errors.As(err, &ue):
		return ExitUsage
	default:
		return ExitRuntime
	}
}

// NewRootCmd builds the any-rag root command.
func NewRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "any-rag",
		Short:         "RAG service, CLI and MCP server in a single binary",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return &UsageError{Err: err} })
	addConfigFlags(root)
	root.AddCommand(newVersionCmd(), newConfigCmd())
	return root
}
