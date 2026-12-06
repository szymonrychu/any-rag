package config

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// ErrInvalid marks an error caused by invalid configuration; the CLI maps it to
// the config exit code (78) wherever it surfaces.
var ErrInvalid = errors.New("invalid configuration")

// Role is one thing a server instance does.
type Role string

// Server roles.
const (
	RoleAPI    Role = "api"
	RoleMCP    Role = "mcp"
	RoleUI     Role = "ui"
	RoleWorker Role = "worker"
)

// roles are the valid server roles; Default enables all of them.
var roles = []string{string(RoleAPI), string(RoleMCP), string(RoleUI), string(RoleWorker)}

var nameRe = regexp.MustCompile(`^[a-z0-9_-]+$`)

// Validate checks the configuration and reports every problem at once.
func (c Config) Validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	checkName := func(path, name string) {
		if !nameRe.MatchString(name) {
			bad("%s.name: %q must match [a-z0-9_-] (lowercase)", path, name)
		}
	}
	oneOf := func(path, val string, allowed ...string) {
		if !slices.Contains(allowed, val) {
			bad("%s: %q is not one of %v", path, val, allowed)
		}
	}

	oneOf("database.driver", c.Database.Driver, "sqlite", "postgres")
	if c.Database.URL == "" {
		bad("database.url: required")
	}
	names := make([]string, 0, len(c.Embedders))
	for name := range c.Embedders {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		e := c.Embedders[name]
		checkName("embedders."+name, name)
		oneOf("embedders."+name+".kind", e.Kind, EmbedderKindOpenAI, EmbedderKindLocal)
		if e.Model == "" {
			bad("embedders.%s.model: required", name)
		}
		if e.Kind == EmbedderKindOpenAI && e.Dimensions <= 0 {
			bad("embedders.%s.dimensions: must be > 0 for kind openai", name)
		}
	}
	oneOf("rerank.kind", c.Rerank.Kind, RerankKindTEI, RerankKindJina, RerankKindCohere)
	if c.Rerank.TopN < 1 {
		bad("rerank.top_n: must be at least 1")
	}
	seen := map[string]bool{}
	for i, col := range c.Collections {
		if col.Name == "" || seen[col.Name] {
			bad("collections[%d].name: %q is empty or duplicated", i, col.Name)
		}
		if col.Name != "" {
			checkName(fmt.Sprintf("collections[%d]", i), col.Name)
		}
		seen[col.Name] = true
		if _, ok := c.Embedders[col.Embedder]; !ok {
			bad("collections[%d].embedder: %q is not a defined embedder", i, col.Embedder)
		}
	}
	for i, r := range c.Server.Roles {
		oneOf(fmt.Sprintf("server.roles[%d]", i), r, roles...)
	}
	if c.Queue.Workers < 1 {
		bad("queue.workers: must be at least 1")
	}
	if c.Queue.MaxAttempts < 1 {
		bad("queue.max_attempts: must be at least 1")
	}
	if c.Sync.TombstoneRetention <= 0 {
		bad("sync.tombstone_retention: must be > 0 (tombstones expire after it)")
	}
	if iss := c.Auth.OIDC.Issuer; iss != "" {
		if u, err := url.Parse(iss); err != nil || u.Host == "" || u.Scheme != "https" && (u.Scheme != "http" || !loopback(u.Hostname())) {
			bad("auth.oidc.issuer: %q must be an https URL (http only on a loopback host)", iss)
		}
	}
	for _, from := range slices.Sorted(maps.Keys(c.Auth.Claims.GroupsMap)) {
		if to := c.Auth.Claims.GroupsMap[from]; to == "" || to == rag.WildcardGroup {
			bad("auth.claims.groups_map.%s: %q is not a group a token may grant (empty, or the wildcard reserved for local.principal.groups)", from, to)
		}
	}
	if !rag.TenantID(c.Tenancy.DefaultTenant).Valid() {
		bad("tenancy.default_tenant: %q must match %s", c.Tenancy.DefaultTenant, rag.TenantPattern)
	}
	if c.Tenancy.RequireClaim && c.Auth.Claims.Tenant == "" {
		bad("tenancy.require_claim: needs auth.claims.tenant")
	}
	if err := c.Access.Validate(); err != nil {
		errs = append(errs, err)
	}
	oneOf("log.level", c.Log.Level, "debug", "info", "warn", "error")
	oneOf("log.format", c.Log.Format, "text", "json")
	return errors.Join(errs...)
}

// Validate reports the first problem in the access section: the reserved
// wildcard group in admins or rule groups, or a malformed collection or path glob.
func (a Access) Validate() error {
	if slices.Contains(a.Admins, rag.WildcardGroup) {
		return fmt.Errorf("access.admins: group %q is reserved for local.principal.groups", rag.WildcardGroup)
	}
	for i, r := range a.Rules {
		if slices.Contains(r.Read, rag.WildcardGroup) || slices.Contains(r.Write, rag.WildcardGroup) {
			return fmt.Errorf("access.rules[%d]: group %q is reserved for local.principal.groups", i, rag.WildcardGroup)
		}
		for _, g := range []string{r.Collection, r.Path} {
			for seg := range strings.SplitSeq(g, "/") {
				if _, err := path.Match(seg, ""); err != nil {
					return fmt.Errorf("access.rules[%d]: glob %q: %w", i, g, err)
				}
			}
		}
	}
	return nil
}

// loopback reports whether host is localhost or a loopback IP.
func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ValidateServe checks what only a serving process needs, on top of Validate:
// with an issuer the server verifies tokens for an audience and names itself
// by server.public_url, and the ui role also logs browsers in. Client commands
// (login, whoami, search) never call it, so a CLI config needs only the issuer
// and client_id.
func (c Config) ValidateServe() error {
	if c.Auth.OIDC.Issuer == "" {
		return nil
	}
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if c.Auth.OIDC.Audience == "" {
		bad("auth.oidc.audience: required to serve when auth.oidc.issuer is set")
	}
	if c.Server.PublicURL == "" {
		bad("server.public_url: required to serve when auth.oidc.issuer is set (it names the protected resource)")
	}
	if c.Server.Has(RoleUI) {
		if c.Auth.OIDC.ClientID == "" {
			bad("auth.oidc.client_id: required to serve when auth.oidc.issuer is set and server.roles has ui (browser login)")
		}
		if len(c.UI.SessionKey) < 32 {
			bad("ui.session_key: at least 32 characters required to serve when auth.oidc.issuer is set and server.roles has ui")
		}
	}
	return errors.Join(errs...)
}
