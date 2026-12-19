// Package api is the HTTP front end of rag.Service: the /api/v1 routes, health
// and readiness, and the server lifecycle. It depends on rag only.
package api

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/szymonrychu/any-rag/internal/metrics"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// Authenticator derives the principal of a request: rag.ErrUnauthenticated
// gives 401, rag.ErrForbidden 403. serve installs Local, or the OIDC verifier
// of internal/auth when an issuer is configured.
type Authenticator func(r *http.Request) (rag.Principal, error)

// Local authenticates every request as p (local, unauthenticated mode).
func Local(p rag.Principal) Authenticator {
	return func(*http.Request) (rag.Principal, error) { return p, nil }
}

// TenantLister lists the tenants the caller of r is granted and the default
// among them (empty when none), ignoring the tenant header.
type TenantLister func(r *http.Request) (tenants []string, def string, err error)

// DefaultMaxUpload bounds one upload request body.
const DefaultMaxUpload = 64 << 20

// DefaultGrace is how long Serve waits for in-flight requests on shutdown.
const DefaultGrace = 10 * time.Second

// Options configure New.
type Options struct {
	// Service serves the /api/v1 routes; nil serves only health and readiness
	// (a worker-only instance).
	Service rag.Service
	// Auth derives the principal; required with Service or MCP.
	Auth Authenticator
	// Tenants lists the caller's granted tenants for GET /api/v1/tenants; nil
	// lists the one tenant of the principal Auth derives.
	Tenants TenantLister
	// Resource, when set (token authentication), is served as RFC 9728
	// protected resource metadata and named in the WWW-Authenticate header
	// of every 401.
	Resource *ProtectedResource
	// MCP, when set, is mounted at /mcp behind Auth; it reads the caller with
	// PrincipalFrom.
	MCP http.Handler
	// UI, when set, serves every path the API does not claim (mounted at "/").
	UI http.Handler
	// Metrics, when set, records every request by route pattern and serves
	// GET /metrics on this handler unless MetricsSeparate (the process then
	// serves Metrics.Handler on its own listener). The endpoint is
	// unauthenticated, like /healthz.
	Metrics         *metrics.Metrics
	MetricsSeparate bool
	MaxUpload       int64
	Grace           time.Duration
	Log             *slog.Logger
}

// ProtectedResource is the RFC 9728 metadata of this resource server. any-rag
// is never an authorization server: it only points at the issuer.
type ProtectedResource struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
	ScopesSupported        []string `json:"scopes_supported"`
	path                   string
}

// MetadataPath is where the protected resource metadata is served.
const MetadataPath = "/.well-known/oauth-protected-resource"

// Scopes is the space-separated scope set clients are told to request: the
// scopes of the OIDC client the UI and MCP connectors log in with.
const Scopes = "openid profile email offline_access"

// NewProtectedResource describes the resource at publicURL (a trailing slash
// is dropped) whose tokens issuer signs, presented in the Authorization header.
func NewProtectedResource(publicURL, issuer string) *ProtectedResource {
	return &ProtectedResource{Resource: strings.TrimSuffix(publicURL, "/"),
		AuthorizationServers: []string{issuer}, BearerMethodsSupported: []string{"header"}, ScopesSupported: strings.Fields(Scopes)}
}

// ChallengeFor is the WWW-Authenticate value of a 401 to r: the metadata
// document and the scopes to request. When r carried a bearer token that was
// refused it adds error="invalid_token" (RFC 6750), which tells the client to
// refresh its token and not to start a new login.
func (p *ProtectedResource) ChallengeFor(r *http.Request) string {
	c := `Bearer resource_metadata="` + p.MetadataURL() + `", scope="` + Scopes + `"`
	if scheme, _, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		c = strings.Replace(c, "Bearer ", `Bearer error="invalid_token", `, 1)
	}
	return c
}

// MetadataURL is the absolute URL of the metadata document, as named in the
// WWW-Authenticate header of a 401. For a path resource (ForPath) it is the
// RFC 9728 path-suffixed URL.
func (p *ProtectedResource) MetadataURL() string {
	return strings.TrimSuffix(p.Resource, p.path) + MetadataPath + p.path
}

// ForPath describes the resource at path under p, as MCP clients require the
// metadata resource to equal the endpoint URL they were given.
func (p *ProtectedResource) ForPath(path string) *ProtectedResource {
	return &ProtectedResource{Resource: p.Resource + path, AuthorizationServers: p.AuthorizationServers,
		BearerMethodsSupported: p.BearerMethodsSupported, ScopesSupported: p.ScopesSupported, path: path}
}

// Server is the HTTP server of one any-rag instance.
type Server struct {
	o        Options
	mux      *http.ServeMux
	h        http.Handler
	draining atomic.Bool
}

// New builds the server and registers its routes.
func New(o Options) *Server {
	if o.MaxUpload <= 0 {
		o.MaxUpload = DefaultMaxUpload
	}
	if o.Grace <= 0 {
		o.Grace = DefaultGrace
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	s := &Server{o: o, mux: http.NewServeMux()}
	for _, rt := range s.routes() {
		if rt.needs == needService && o.Service == nil || rt.needs == needResource && o.Resource == nil {
			continue
		}
		s.mux.HandleFunc(rt.pattern, rt.h)
	}
	if o.MCP != nil {
		var res *ProtectedResource
		if o.Resource != nil {
			res = o.Resource.ForPath(MCPPath)
			s.mux.HandleFunc("GET "+MetadataPath+MCPPath, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, res) })
		}
		s.mux.Handle(MCPPath, s.authenticated(o.MCP, res))
	}
	if o.Metrics != nil && !o.MetricsSeparate {
		s.mux.Handle("GET /metrics", o.Metrics.Handler())
	}
	if o.UI != nil {
		s.mux.Handle("/", o.UI)
	}
	s.h = o.Metrics.HTTP(s.mux)
	return s
}

// MCPPath is where the MCP streamable HTTP endpoint is mounted.
const MCPPath = "/mcp"

type principalKey struct{}

// PrincipalFrom returns the principal authenticated handlers (Options.MCP)
// run as; ok is false outside one.
func PrincipalFrom(ctx context.Context) (p rag.Principal, ok bool) {
	p, ok = ctx.Value(principalKey{}).(rag.Principal)
	return p, ok
}

// authenticated runs h with the request's principal in its context, or fails
// the request as the API does, a 401 naming the metadata of res.
func (s *Server) authenticated(h http.Handler, res *ProtectedResource) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.o.Auth(r)
		if err != nil {
			s.failFor(w, r, err, res)
			return
		}
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	})
}

// Handler is the root handler.
func (s *Server) Handler() http.Handler { return s.h }

type status struct {
	Status string `json:"status"`
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, status{"ok"})
}

func (s *Server) resourceMetadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.o.Resource)
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	if s.draining.Load() {
		writeJSON(w, http.StatusServiceUnavailable, status{"shutting down"})
		return
	}
	if s.o.Service != nil {
		if err := s.o.Service.Ready(r.Context()); err != nil {
			s.o.Log.Error("readiness check failed", "error", err)
			writeJSON(w, http.StatusServiceUnavailable, status{"store unavailable"})
			return
		}
	}
	writeJSON(w, http.StatusOK, status{"ready"})
}

// Serve serves on ln until ctx is done, then fails readiness and shuts down
// gracefully: in-flight requests get Grace to finish. It returns nil after a
// clean shutdown.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: s.h, ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	s.draining.Store(true)
	sctx, cancel := context.WithTimeout(context.Background(), s.o.Grace)
	defer cancel()
	err := srv.Shutdown(sctx)
	if serr := <-done; !errors.Is(serr, http.ErrServerClosed) && err == nil {
		err = serr
	}
	return err
}
