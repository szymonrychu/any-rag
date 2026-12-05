package cli

import (
	"context"
	"errors"
	"net"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/engine"
)

func newServeCmd(deps *rootDeps) *cobra.Command {
	var listen string
	var insecure bool
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the HTTP service (API and queue worker, per server.roles)",
		Long: "Serve the HTTP API and run queue workers, as selected by server.roles.\n\n" +
			"A listen address that is not loopback is refused while auth.oidc.issuer is unset, unless --insecure is given.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("listen") {
				cfg.Server.Listen = listen
			}
			if err := api.CheckBind(cfg.Server.Listen, cfg.Auth.OIDC.Issuer != "", insecure); err != nil {
				return &ConfigError{Err: err}
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return serve(ctx, cmd, cfg, deps.engineOpts)
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "", "listen address (overrides server.listen)")
	cmd.Flags().BoolVar(&insecure, "insecure", false, "allow a non-loopback listen address without authentication")
	return cmd
}

func serve(ctx context.Context, cmd *cobra.Command, cfg *config.Config, opts []engine.Option) (err error) {
	log := NewLogger(cmd.ErrOrStderr(), cfg.Log.Level, cfg.Log.Format)
	e, err := engine.New(ctx, cfg, opts...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, e.Close()) }()
	ln, err := net.Listen("tcp", cfg.Server.Listen)
	if err != nil {
		return err
	}
	o := api.Options{Log: log}
	if slices.Contains(cfg.Server.Roles, "api") {
		o.Service, o.Auth = e, api.Local(e.LocalPrincipal())
	}
	srv := api.New(o)
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	workers := make(chan error, 1)
	if slices.Contains(cfg.Server.Roles, "worker") {
		go func() { workers <- e.Run(wctx, cfg.Queue.Workers) }()
	} else {
		workers <- nil
	}
	log.Info("serving", "addr", ln.Addr().String(), "roles", cfg.Server.Roles)
	err = srv.Serve(ctx, ln)
	cancel()
	if werr := <-workers; !errors.Is(werr, context.Canceled) {
		err = errors.Join(err, werr)
	}
	return err
}
