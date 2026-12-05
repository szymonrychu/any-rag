package cli

import (
	"context"
	"errors"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/web"
)

func newUICmd(deps *rootDeps) *cobra.Command {
	var listen string
	var insecure bool
	cmd := &cobra.Command{
		Use:   "ui",
		Short: "Run the web UI on the local machine (browses the remote when remote.url is set)",
		Long: "Serve the web UI over the same service the data commands use: the local database, or the remote instance when remote.url is set.\n\n" +
			"A listen address that is not loopback is refused unless --insecure is given: the UI acts as one fixed principal.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("listen") {
				cfg.Server.Listen = listen
			}
			if err := api.CheckBind(cfg.Server.Listen, false, insecure); err != nil {
				return &ConfigError{Err: err}
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return runUI(ctx, cmd, cfg, deps)
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "", "listen address (overrides server.listen)")
	cmd.Flags().BoolVar(&insecure, "insecure", false, "allow a non-loopback listen address without authentication")
	return cmd
}

func runUI(ctx context.Context, cmd *cobra.Command, cfg *config.Config, deps *rootDeps) (err error) {
	log := NewLogger(cmd.ErrOrStderr(), cfg.Log.Level, cfg.Log.Format)
	var svc rag.Service
	var p rag.Principal
	workers := make(chan error, 1)
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if cfg.Remote.URL != "" {
		if deps.remote == nil {
			return &ConfigError{Err: errors.New("remote.url is set but the remote client is not available in this build")}
		}
		if svc, p, err = deps.remote(cfg); err != nil {
			return err
		}
		workers <- nil
	} else {
		var e *engine.Engine
		if e, err = engine.New(ctx, cfg, deps.engineOpts...); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, e.Close()) }()
		svc, p = e, e.LocalPrincipal()
		// Uploads from the UI are embedded by the same process.
		go func() { workers <- e.Run(wctx, cfg.Queue.Workers) }()
	}
	ln, err := net.Listen("tcp", cfg.Server.Listen)
	if err != nil {
		return err
	}
	if deps.onListen != nil {
		deps.onListen(ln.Addr())
	}
	srv := api.New(api.Options{Log: log, UI: web.New(web.Options{Service: svc, Auth: api.Local(p), Log: log})})
	log.Info("serving ui", "addr", ln.Addr().String())
	err = srv.Serve(ctx, ln)
	cancel()
	if werr := <-workers; !errors.Is(werr, context.Canceled) {
		err = errors.Join(err, werr)
	}
	return err
}
