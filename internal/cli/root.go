// Package cli holds the cobra command tree.
package cli

import (
	"context"
	"errors"
	"net"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/client"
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
	// remote opens the service of a configured remote.url (client.Open unless a test injects one).
	remote func(cfg *config.Config) (rag.Service, rag.Principal, error)
	// openBrowser launches the browser of 'login --browser'.
	openBrowser func(url string) error
}

// depsKey carries the root dependencies to every command through its context.
type depsKey struct{}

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
	deps := &rootDeps{modelManager: func(dir string) *models.Manager { return models.NewManager(dir) }, remote: client.Open, openBrowser: openBrowser}
	for _, o := range opts {
		o(deps)
	}
	root := &cobra.Command{
		Use:           "any-rag",
		Short:         "RAG service, CLI and MCP server in a single binary",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentPreRun = func(cmd *cobra.Command, _ []string) {
		cmd.SetContext(context.WithValue(cmd.Context(), depsKey{}, deps))
	}
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return &UsageError{Err: err} })
	addConfigFlags(root)
	// Only the data commands print a result, so only they take -o/--output.
	data := []*cobra.Command{newCollectionsCmd(), newIngestCmd(), newSearchCmd(), newEvalCmd(), newGetCmd(), newDeleteCmd(), newMetaCmd(), newSkillsCmd(), newJobsCmd(), newExportCmd(), newImportCmd(), newSyncCmd(true), newSyncCmd(false)}
	for _, c := range append(data, newLinkCmds()...) {
		addOutputFlag(c)
		root.AddCommand(c)
	}
	root.AddCommand(newAdminCmd(), newMigrateCmd(), newVersionCmd(), newConfigCmd(), newModelsCmd(deps), newWhoamiCmd(), newLoginCmd(deps), newLogoutCmd(), newServeCmd(deps), newUICmd(deps), newMCPCmd(deps))
	return root
}
