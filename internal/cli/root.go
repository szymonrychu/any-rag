// Package cli holds the cobra command tree.
package cli

import (
	"errors"
	"net"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/models"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// Process exit codes.
const (
	ExitRuntime = 1
	ExitUsage   = 2
	ExitConfig  = 78
)

// ConfigError marks an error caused by invalid configuration (exit 78). It
// unwraps to config.ErrInvalid, the one sentinel ExitCode maps to 78.
type ConfigError struct{ Err error }

func (e *ConfigError) Error() string   { return e.Err.Error() }
func (e *ConfigError) Unwrap() []error { return []error{e.Err, config.ErrInvalid} }

// UsageError marks an error caused by bad command-line usage (exit 2).
type UsageError struct{ Err error }

func (e *UsageError) Error() string { return e.Err.Error() }
func (e *UsageError) Unwrap() error { return e.Err }

// ExitCode maps an error to a process exit code; nil maps to 0.
func ExitCode(err error) int {
	var ue *UsageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, config.ErrInvalid):
		return ExitConfig
	case errors.As(err, &ue):
		return ExitUsage
	default:
		return ExitRuntime
	}
}

// RootOption customises NewRootCmd (tests inject collaborators).
type RootOption func(*rootDeps)

type rootDeps struct {
	modelManager func(cacheDir string) *models.Manager
	engineOpts   []engine.Option
	onListen     func(net.Addr)
	// remote opens the service of a configured remote.url; nil until the
	// remote client lands (M19).
	remote func(cfg *config.Config) (rag.Service, rag.Principal, error)
}

// WithRemote sets how a configured remote.url becomes a rag.Service (tests inject one).
func WithRemote(f func(cfg *config.Config) (rag.Service, rag.Principal, error)) RootOption {
	return func(d *rootDeps) { d.remote = f }
}

// WithOnListen registers a callback that serve calls with the bound address
// once it listens (tests use it to learn the port of ":0").
func WithOnListen(f func(net.Addr)) RootOption {
	return func(d *rootDeps) { d.onListen = f }
}

// WithEngineOptions passes options to the engine serve builds (tests inject a stub embedder).
func WithEngineOptions(o ...engine.Option) RootOption {
	return func(d *rootDeps) { d.engineOpts = append(d.engineOpts, o...) }
}

// WithModelManager replaces how the model cache manager is built from models.cache_dir.
func WithModelManager(f func(cacheDir string) *models.Manager) RootOption {
	return func(d *rootDeps) { d.modelManager = f }
}

// NewRootCmd builds the any-rag root command.
func NewRootCmd(opts ...RootOption) *cobra.Command {
	deps := &rootDeps{modelManager: func(dir string) *models.Manager { return models.NewManager(dir) }}
	for _, o := range opts {
		o(deps)
	}
	root := &cobra.Command{
		Use:           "any-rag",
		Short:         "RAG service, CLI and MCP server in a single binary",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return &UsageError{Err: err} })
	addConfigFlags(root)
	// Only the data commands print a result, so only they take -o/--output.
	for _, c := range []*cobra.Command{newCollectionsCmd(), newIngestCmd(), newSearchCmd(), newGetCmd(), newDeleteCmd(), newJobsCmd(), newExportCmd(), newImportCmd()} {
		addOutputFlag(c)
		root.AddCommand(c)
	}
	root.AddCommand(newVersionCmd(), newConfigCmd(), newModelsCmd(deps), newWhoamiCmd(), newServeCmd(deps), newUICmd(deps))
	return root
}
