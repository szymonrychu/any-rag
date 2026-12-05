package cli

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
			"with the token from ANY_RAG_REMOTE__TOKEN or the login cache; otherwise the tools use the local database and the local principal.",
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
				t := &mcp.IOTransport{Reader: io.NopCloser(cmd.InOrStdin()), Writer: nopWriteCloser{out}}
				return mcpserver.New(svc, mcpserver.Fixed(p), log, mcpserver.Options{}).Run(ctx, t)
			})
		},
	}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
