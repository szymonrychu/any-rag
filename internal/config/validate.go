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
	if c.Database.MaxConnections < 0 {
		bad("database.max_connections: must not be negative")
	}
	if c.Database.AcquireTimeout < 0 {
		bad("database.acquire_timeout: must not be negative")
	}
	if c.Search.Timeout < 0 {
		bad("search.timeout: must not be negative")
	}
	if c.Search.MaxPerCaller < 0 {
		bad("search.max_per_caller: must not be negative")
	}
	if c.Views.Listen != "" {
		if _, _, err := net.SplitHostPort(c.Views.Listen); err != nil {
			bad("views.listen: %v", err)
		}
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
	seenSkill := map[string]bool{}
	for i, sk := range c.Skills.Items {
		p := fmt.Sprintf("skills.items[%d]", i)
		switch {
		case !skillNameRe.MatchString(sk.Name):
			bad("%s.name: %q must be 1-64 characters of a-z, 0-9 or -, starting with a letter or digit", p, sk.Name)
		case seenSkill[sk.Name]:
			bad("%s.name: %q is duplicated", p, sk.Name)
		}
		seenSkill[sk.Name] = true
		hasBody := sk.Content != "" || sk.File != ""
		if sk.Name == BuiltinSkill && !hasBody {
			continue // keeps the built-in body (a bare item re-enables it)
		}
		if sk.Description == "" {
			bad("%s.description: required", p)
		}
		if (sk.Content == "") == (sk.File == "") {
			bad("%s: set exactly one of content and file", p)
		}
	}
	seenField := map[string]bool{}
	for i, f := range c.Meta.Fields {
		p := fmt.Sprintf("meta.fields[%d]", i)
		if !rag.ValidMetaKey(f.Name) {
			bad("%s.name: %q must be 1-%d characters of a-z, 0-9, _, . or -", p, f.Name, rag.MetaMaxKeyLen)
		} else if seenField[f.Name] {
			bad("%s.name: %q is duplicated", p, f.Name)
		}
		seenField[f.Name] = true
		if _, err := regexp.Compile(f.Pattern); err != nil {
			bad("%s.pattern: %v", p, err)
		}
		for _, g := range f.Collections {
			if _, err := path.Match(g, ""); err != nil {
				bad("%s.collections: %q is not a valid glob", p, g)
			}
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
		if u, err := url.Parse(iss); err != nil || u.Host == "" || u.Scheme != "https" && (u.Scheme != "http" || !Loopback(u.Hostname())) {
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
	if len(c.Tenancy.Tenants) > 0 {
		if c.Auth.Claims.Tenant != "" {
			bad("auth.claims.tenant: mutually exclusive with tenancy.tenants")
		}
		if c.Tenancy.RequireClaim {
			bad("tenancy.require_claim: incompatible with tenancy.tenants")
		}
	}
	tenants := map[string]bool{}
	for i, t := range c.Tenancy.Tenants {
		p := fmt.Sprintf("tenancy.tenants[%d]", i)
		if !rag.TenantID(t.Name).Valid() {
			bad("%s.name: %q must match %s", p, t.Name, rag.TenantPattern)
		} else if tenants[t.Name] {
			bad("%s.name: %q is duplicated", p, t.Name)
		} else {
			tenants[t.Name] = true
		}
		if len(t.Groups) == 0 {
			bad("%s.groups: at least one group required", p)
		}
		if slices.Contains(t.Groups, rag.WildcardGroup) {
			bad("%s.groups: group %q is reserved for local.principal.groups", p, rag.WildcardGroup)
		}
		if err := t.Access.Validate(); err != nil {
			bad("%s.%w", p, err)
		}
	}
	if f := c.Tenancy.Feed; f.URL != "" {
		if u, err := url.Parse(f.URL); err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
			bad("tenancy.feed.url: %q must be an http or https URL", f.URL)
		}
		if len(c.Tenancy.Tenants) == 0 {
			bad("tenancy.feed.url: needs tenancy.tenants")
		}
		if f.TokenFile == "" {
			bad("tenancy.feed.token_file: required with tenancy.feed.url")
		}
		if f.Every <= 0 {
			bad("tenancy.feed.every: must be positive")
		}
		if f.Stale < f.Every {
			bad("tenancy.feed.stale: must be at least tenancy.feed.every")
		}
		if len(f.Groups) == 0 || slices.Contains(f.Groups, rag.WildcardGroup) {
			bad("tenancy.feed.groups: at least one group required, never %q", rag.WildcardGroup)
		}
		for _, id := range f.Reserved {
			if !rag.TenantID(id).Valid() {
				bad("tenancy.feed.reserved: %q must match %s", id, rag.TenantPattern)
			}
		}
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

// Loopback reports whether host is localhost or a loopback IP.
func Loopback(host string) bool {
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

var skillNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
