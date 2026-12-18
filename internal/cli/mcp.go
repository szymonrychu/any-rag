package cli

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/mcpserver"
	"github.com/szymonrychu/any-rag/internal/rag"
)

func newMCPCmd(deps *rootDeps) *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Run the MCP server over stdio (proxies to the remote when remote.url is set)",
		Long: "Serve the MCP tools over stdin and stdout for a local MCP client.\n\n" +
			"Stdout carries only MCP messages: logs go to stderr. With remote.url set every tool call is an API call to the remote, " +
			"with the token from ANY_RAG_REMOTE__TOKEN or, without it, the login of 'any-rag login' (refreshed on use; without a valid login each call answers 'login required' and a new login is picked up without a restart); otherwise the tools use the local database and the local principal.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Guard stdout before anything else runs: the protocol writer keeps
			// the real stdout and any stray write to os.Stdout lands on stderr.
			out := cmd.OutOrStdout()
			if out == os.Stdout {
				os.Stdout = os.Stderr
				defer func() { os.Stdout = out.(*os.File) }()
			}
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			log := NewLogger(cmd.ErrOrStderr(), cfg.Log.Level, cfg.Log.Format)
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return withTarget(ctx, cfg, deps, func(ctx context.Context, svc rag.Service, p rag.Principal) error {
				instr, err := instructions(ctx, cfg, svc, p)
				if errors.Is(err, rag.ErrUnauthenticated) {
					// No valid login is no reason to refuse to start: each call
					// answers 'login required' and a new login is picked up.
					log.Warn("serving without instructions: " + err.Error())
					instr, err = "", nil
				}
				if err != nil {
					return err
				}
				t := mcpserver.StdioTransport(cmd.InOrStdin(), out)
				return mcpserver.New(svc, mcpserver.Fixed(p), log, mcpserver.Options{Instructions: instr}).Run(ctx, t)
			})
		},
	}
}
