package cli

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/auth"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/mcpserver"
	"github.com/szymonrychu/any-rag/internal/metrics"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/tenancyfeed"
	"github.com/szymonrychu/any-rag/internal/version"
	"github.com/szymonrychu/any-rag/internal/web"
)

func newServeCmd(deps *rootDeps) *cobra.Command {
	var listen string
	var insecure bool
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the HTTP service (API and queue worker, per server.roles)",
		Long: "Serve the HTTP API and run queue workers, as selected by server.roles.\n\n" +
			"With auth.oidc.issuer set every API request needs a bearer token from that issuer. Without it every client acts as the local principal, so a listen address that is not loopback is refused unless --insecure is given.\n\n" +
			"A local tenant (--tenant or ANY_RAG_TENANT) also applies to serve: it becomes the server's default tenant and selects the per-tenant sqlite file.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			if err := cfg.ValidateServe(); err != nil {
				return &ConfigError{Err: err}
			}
			if cmd.Flags().Changed("listen") {
				cfg.Server.Listen = listen
			}
			if err := api.CheckBind(cfg.Server.Listen, cfg.Auth.OIDC.Issuer != "", insecure); err != nil {
				return &ConfigError{Err: err}
			}
			if cfg.Views.Listen != "" {
				if err := api.CheckBind(cfg.Views.Listen, cfg.Auth.OIDC.Issuer != "", insecure); err != nil {
					return &ConfigError{Err: err}
				}
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return runServe(ctx, cmd, cfg, deps)
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "", "listen address (overrides server.listen)")
	cmd.Flags().BoolVar(&insecure, "insecure", false, "allow a non-loopback listen address without authentication")
	return cmd
}

func runServe(ctx context.Context, cmd *cobra.Command, cfg *config.Config, deps *rootDeps) (err error) {
	log := NewLogger(cmd.ErrOrStderr(), cfg.Log.Level, cfg.Log.Format)
	if cfg.Remote.URL != "" {
		log.Warn("remote.url is ignored by serve: serve always uses its own database")
	}
	var mx *metrics.Metrics
	engineOpts := deps.engineOpts
	if cfg.Server.Metrics.Enabled {
		mx = metrics.New(version.Version, version.Commit)
		engineOpts = append(slices.Clone(engineOpts), engine.WithMetrics(mx))
	}
	e, err := engine.New(ctx, cfg, engineOpts...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, e.Close()) }()
	o := api.Options{Log: log, Metrics: mx, MetricsSeparate: cfg.Server.Metrics.Listen != ""}
	authn := api.Local(e.LocalPrincipal())
	var login *web.OIDC
	if iss := cfg.Auth.OIDC.Issuer; iss != "" && (cfg.Server.Has(config.RoleAPI) || cfg.Server.Has(config.RoleMCP) || cfg.Server.Has(config.RoleUI)) {
		v, err := auth.New(ctx, cfg.Auth, cfg.Tenancy, e.Resolve)
		if err != nil {
			return err
		}
		authn = v.Authenticate
		o.Tenants = v.ListTenants
		if feed := cfg.Tenancy.Feed; feed.URL != "" {
			follower := tenancyfeed.New(feed, cfg.Tenancy.Tenants, func(ctx context.Context, tenants []config.TenantConfig) error {
				if err := e.SetTenants(ctx, tenants); err != nil {
					return err
				}
				v.SetTenants(tenants)
				return nil
			}, tenancyfeed.WithLogger(log))
			fctx, stopFeed := context.WithCancel(ctx)
			defer stopFeed()
			go follower.Run(fctx)
		}
		o.Resource = api.NewProtectedResource(cfg.Server.PublicURL, iss)
		if cfg.Server.Has(config.RoleUI) {
			login, err = web.NewOIDC(ctx, web.OIDCConfig{
				Issuer: iss, ClientID: cfg.Auth.OIDC.ClientID, RedirectURL: strings.TrimRight(cfg.Server.PublicURL, "/") + "/auth/callback",
				SessionKey: cfg.UI.SessionKey, Sessions: e.Sessions(), SigningAlgs: auth.SigningAlgs, Map: v.MapClaims, Select: v.Select, Tenants: v.Tenants, Resolve: e.Resolve, Log: log,
			})
			if err != nil {
				return err
			}
		}
	}
	if cfg.Server.Has(config.RoleAPI) {
		o.Service, o.Auth = e, authn
	}
	if cfg.Server.Has(config.RoleMCP) {
		o.Auth = authn
		instr, err := instructions(ctx, cfg, e, rag.Principal{})
		if err != nil {
			return err
		}
		o.MCP = mcpserver.Handler(e, func(ctx context.Context) (rag.Principal, error) {
			if p, ok := api.PrincipalFrom(ctx); ok {
				return p, nil
			}
			return rag.Principal{}, rag.ErrUnauthenticated
		}, log, mcpserver.Options{MaxContent: o.MaxUpload, Instructions: instr})
	}
	if cfg.Server.Has(config.RoleUI) {
		wo := web.Options{Service: e, Auth: authn, Resource: o.Resource, Log: log}
		if login != nil {
			// Browsers log in with the code flow; a bearer header still works.
			wo.OIDC = login
		}
		o.UI = web.New(wo)
	}
	ln, err := net.Listen("tcp", cfg.Server.Listen)
	if err != nil {
		return err
	}
	if deps.onListen != nil {
		deps.onListen(ln.Addr())
	}
	srv := api.New(o)
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// workers carries the worker result; without the worker role it is pre-filled
	// with nil so the wait below does not block.
	if mx != nil && cfg.Server.Metrics.Listen != "" {
		mln, err := net.Listen("tcp", cfg.Server.Metrics.Listen)
		if err != nil {
			return err
		}
		mmux := http.NewServeMux()
		mmux.Handle("GET /metrics", mx.Handler())
		msrv := &http.Server{Handler: mmux, ReadHeaderTimeout: 10 * time.Second}
		go func() { _ = msrv.Serve(mln) }()
		defer func() { _ = msrv.Close() }()
	}
	if cfg.Server.Has(config.RoleAPI) && cfg.Views.Listen != "" {
		vln, err := net.Listen("tcp", cfg.Views.Listen)
		if err != nil {
			return err
		}
		vsrv := &http.Server{Handler: web.NewViews(web.Options{Service: e, Auth: authn, Resource: o.Resource, Log: log}), ReadHeaderTimeout: 10 * time.Second}
		go func() { _ = vsrv.Serve(vln) }()
		defer func() { _ = vsrv.Close() }()
		log.Info("serving views", "addr", vln.Addr().String())
	}
	workers := make(chan error, 1)
	if cfg.Server.Has(config.RoleWorker) {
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
