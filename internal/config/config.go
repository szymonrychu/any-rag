// Package config defines the typed configuration, its loaders and validation.
package config

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the single source of truth for every setting.
type Config struct {
	Database    Database            `koanf:"database" yaml:"database"`       // Store selection.
	Embedders   map[string]Embedder `koanf:"embedders" yaml:"embedders"`     // Embedders by name.
	Collections []Collection        `koanf:"collections" yaml:"collections"` // Declared collections.
	Search      Search              `koanf:"search" yaml:"search"`           // Search limits.
	Meta        Meta                `koanf:"meta" yaml:"meta"`               // Document meta definitions.
	Skills      Skills              `koanf:"skills" yaml:"skills"`           // Agent skills and MCP instructions.
	Access      Access              `koanf:"access" yaml:"access"`           // Access control.
	Auth        Auth                `koanf:"auth" yaml:"auth"`               // Authentication.
	Tenancy     Tenancy             `koanf:"tenancy" yaml:"tenancy"`         // Tenant derivation.
	Local       Local               `koanf:"local" yaml:"local"`             // Local command identity.
	Remote      Remote              `koanf:"remote" yaml:"remote"`           // Remote instance.
	Server      Server              `koanf:"server" yaml:"server"`           // HTTP server.
	Views       Views               `koanf:"views" yaml:"views"`             // View endpoints.
	UI          UI                  `koanf:"ui" yaml:"ui"`                   // Web UI.
	Queue       Queue               `koanf:"queue" yaml:"queue"`             // Job queue.
	Sync        Sync                `koanf:"sync" yaml:"sync"`               // Change feed.
	Models      Models              `koanf:"models" yaml:"models"`           // Local models.
	Log         Log                 `koanf:"log" yaml:"log"`                 // Logging.
}

// Database selects the store: sqlite or postgres.
type Database struct {
	Driver string `koanf:"driver" yaml:"driver"` // Store backend: sqlite or postgres.
	URL    string `koanf:"url" yaml:"url"`       // Database URL; a sqlite file: URL or a postgres:// URL.

	MaxConnections int           `koanf:"max_connections" yaml:"max_connections"` // Connections in the postgres pool, one of them held by the job listener; 0 uses pgxpool's own default, the larger of 4 and the number of CPUs.
	AcquireTimeout time.Duration `koanf:"acquire_timeout" yaml:"acquire_timeout"` // Longest wait for a connection of the postgres pool; 0 waits without a limit, bounded only by the caller's context.
}

// Search bounds what one search and one caller may take.
type Search struct {
	Timeout      time.Duration `koanf:"timeout" yaml:"timeout"`               // Time for the ranked lists of one search, and again for loading its hits; 0 turns it off.
	MaxPerCaller int           `koanf:"max_per_caller" yaml:"max_per_caller"` // Searches in flight per caller (token subject); 0 turns the limit off.
}

// Embedder describes one embedding model: kind openai or local.
type Embedder struct {
	Kind        string         `koanf:"kind" yaml:"kind"`                 // Embedder kind: openai (HTTP API) or local (in-process model).
	BaseURL     string         `koanf:"base_url" yaml:"base_url"`         // Base URL of the OpenAI-compatible API (kind openai).
	Model       string         `koanf:"model" yaml:"model"`               // Model name.
	Dimensions  int            `koanf:"dimensions" yaml:"dimensions"`     // Embedding vector size.
	APIKey      string         `koanf:"api_key" yaml:"api_key"`           // API key for the embedding API; reference an ENV variable with ${VAR}.
	BatchSize   int            `koanf:"batch_size" yaml:"batch_size"`     // Texts sent per embedding request.
	BatchChars  int            `koanf:"batch_chars" yaml:"batch_chars"`   // Characters sent per embedding request; a longer text is sent alone (openai default 24000).
	MaxTokens   int            `koanf:"max_tokens" yaml:"max_tokens"`     // Maximum input tokens per text (openai default 8000).
	ExtraBody   map[string]any `koanf:"extra_body" yaml:"extra_body"`     // Extra JSON fields merged into every embedding request body.
	Concurrency int            `koanf:"concurrency" yaml:"concurrency"`   // Batches in flight at once; 0 uses the built-in value.
	DocPrefix   string         `koanf:"doc_prefix" yaml:"doc_prefix"`     // Text prepended to every document before embedding; part of the embedding-space identity.
	QueryPrefix string         `koanf:"query_prefix" yaml:"query_prefix"` // Text prepended to every query before embedding; part of the embedding-space identity.
	Normalise   bool           `koanf:"normalise" yaml:"normalise"`       // L2-normalise returned vectors; part of the embedding-space identity.
	Revision    string         `koanf:"revision" yaml:"revision"`         // Model revision pin; part of the embedding-space identity.
}

// Meta defines the internal_meta keys of documents.
type Meta struct {
	Fields []MetaField `koanf:"fields" yaml:"fields"` // Defined internal_meta keys, merged by name across config layers; with any defined, other keys are rejected.
}

// Skills configures the agent skills rendered by skills show and skills install
// and served as MCP instructions. One default skill, any-rag, is built in.
type Skills struct {
	Instructions bool        `koanf:"instructions" yaml:"instructions"` // Serve the enabled skills as MCP server instructions.
	Items        []SkillItem `koanf:"items" yaml:"items"`               // Skills, merged by name across config layers; one named like a built-in replaces it, enabled: false removes it.
	Disabled     []string    `koanf:"disabled" yaml:"disabled"`         // Names removed by enabled: false in any layer; derived while loading, do not set.
}

// BuiltinSkill is the name of the embedded skill; an item with this name and no
// body keeps the built-in one.
const BuiltinSkill = "any-rag"

// SkillItem is one skill: a SKILL.md body that is a Go template over the meta field definitions.
type SkillItem struct {
	Name        string `koanf:"name" yaml:"name"`               // Skill name and install directory; lowercase letters, digits and hyphens.
	Description string `koanf:"description" yaml:"description"` // When an agent should use the skill; the SKILL.md description.
	Content     string `koanf:"content" yaml:"content"`         // Inline body, a Go template with .Fields and .FieldsText; set this or file.
	File        string `koanf:"file" yaml:"file"`               // Body file, relative to the config file that declares it; set this or content.
}

// MetaField defines one internal_meta key.
type MetaField struct {
	Name        string   `koanf:"name" yaml:"name"`               // Key; 1-64 characters of a-z, 0-9, _, . or -.
	Description string   `koanf:"description" yaml:"description"` // What the key holds; shown in MCP tool descriptions and meta fields.
	Pattern     string   `koanf:"pattern" yaml:"pattern"`         // RE2 expression the value must fully match; any value when empty.
	Required    bool     `koanf:"required" yaml:"required"`       // A new document ingested over the API or MCP must set it; the local CLI only warns.
	Collections []string `koanf:"collections" yaml:"collections"` // Collection name globs the key applies to; all collections when empty.
}

// Collection declares a named collection bound to an embedder.
type Collection struct {
	Name        string `koanf:"name" yaml:"name"`                 // Collection name; lowercase letters, digits, - and _.
	Embedder    string `koanf:"embedder" yaml:"embedder"`         // Name of the embedder (key under embedders) used by the collection.
	FTSLanguage string `koanf:"fts_language" yaml:"fts_language"` // Full-text search language; simple when empty.
}

// Access holds the admin groups and the path rules.
type Access struct {
	Admins []string     `koanf:"admins" yaml:"admins"` // Groups with full access to every collection.
	Rules  []AccessRule `koanf:"rules" yaml:"rules"`   // Path rules, evaluated in order.
}

// AccessRule grants read and write groups on a collection and path glob.
type AccessRule struct {
	Name       string   `koanf:"name" yaml:"name"`             // Optional rule name; a layer's rule with the same name merges over the earlier one, enabled: false removes it.
	Collection string   `koanf:"collection" yaml:"collection"` // Collection glob the rule applies to; * matches all. Case-sensitive.
	Path       string   `koanf:"path" yaml:"path"`             // Document path glob; ** matches any depth, zero or more segments, so docs/** also matches docs itself; **.md is not recursive (only a whole ** segment is) and an empty path segment matches only **. Case-sensitive.
	Read       []string `koanf:"read" yaml:"read"`             // Groups allowed to read matching documents; empty hides them from everyone but admins.
	Write      []string `koanf:"write" yaml:"write"`           // Groups allowed to write matching documents.
}

// Auth configures OIDC and claim mapping.
type Auth struct {
	OIDC   OIDC   `koanf:"oidc" yaml:"oidc"`     // OIDC identity provider.
	Claims Claims `koanf:"claims" yaml:"claims"` // Claim mapping.
}

// OIDC identifies the identity provider.
type OIDC struct {
	Issuer   string `koanf:"issuer" yaml:"issuer"`       // OIDC issuer URL (https, or http on a loopback host); empty disables token authentication.
	Audience string `koanf:"audience" yaml:"audience"`   // Expected token audience.
	ClientID string `koanf:"client_id" yaml:"client_id"` // Client ID used by login and the UI.
}

// Claims names the token claims that carry groups and tenant.
type Claims struct {
	Groups       string            `koanf:"groups" yaml:"groups"`               // Token claim that carries the group names: a top-level claim name, else a dotted path such as realm_access.roles.
	GroupsPrefix string            `koanf:"groups_prefix" yaml:"groups_prefix"` // Prefix stripped from group names that carry it, before groups_map applies.
	GroupsMap    map[string]string `koanf:"groups_map" yaml:"groups_map"`       // Renames token groups to the group names used in access rules; a target may not be empty or "*".
	Tenant       string            `koanf:"tenant" yaml:"tenant"`               // Token claim that carries the tenant (same path syntax as groups); empty means tenancy.default_tenant.
}

// Tenancy configures tenant derivation.
type Tenancy struct {
	DefaultTenant string         `koanf:"default_tenant" yaml:"default_tenant"` // Tenant used when no tenant claim is mapped; with tenancy.tenants, the tenant picked when several are granted and none is selected, if it is one of them.
	RequireClaim  bool           `koanf:"require_claim" yaml:"require_claim"`   // Reject tokens that lack the tenant claim.
	Tenants       []TenantConfig `koanf:"tenants" yaml:"tenants"`               // Tenants declared in config; a caller selects one of those its groups admit. Mutually exclusive with auth.claims.tenant and tenancy.require_claim.
	Feed          Feed           `koanf:"feed" yaml:"feed"`                     // Projects feed: tenants added at runtime on top of tenancy.tenants.
}

type Feed struct {
	URL       string        `koanf:"url" yaml:"url"`               // Full URL of the projects feed (GET, bearer token); empty turns the feed off. Needs tenancy.tenants.
	TokenFile string        `koanf:"token_file" yaml:"token_file"` // File holding the bearer token sent to the feed, read on every poll.
	Every     time.Duration `koanf:"every" yaml:"every"`           // Poll interval.
	Stale     time.Duration `koanf:"stale" yaml:"stale"`           // Time without a good poll after which every feed tenant is dropped; declared tenants stay.
	Groups    []string      `koanf:"groups" yaml:"groups"`         // Token groups admitted to every feed tenant.
	Reserved  []string      `koanf:"reserved" yaml:"reserved"`     // Tenant ids a feed may never add, besides the declared ones.
}

// TenantConfig declares one tenant and the groups admitted to it.
type TenantConfig struct {
	Name   string   `koanf:"name" yaml:"name"`     // Tenant id: lowercase letters, digits, - and _, at most 64 characters; unique.
	Groups []string `koanf:"groups" yaml:"groups"` // Token groups admitted to the tenant; at least one, never *.
	Access Access   `koanf:"access" yaml:"access"` // Access control within the tenant, same shape as the top-level access; an empty block falls back to the top-level access block.
}

// Local is the identity used by local, unauthenticated commands.
type Local struct {
	Principal Principal `koanf:"principal" yaml:"principal"` // Identity of local, unauthenticated commands.
}

// Principal is a subject with group memberships.
type Principal struct {
	Subject string   `koanf:"subject" yaml:"subject"` // Subject name.
	Groups  []string `koanf:"groups" yaml:"groups"`   // Group memberships; * (local only) matches every rule group; a document stamped * is readable by no one, and * is rejected in access.admins and rule groups.
}

// Remote points the CLI at a remote instance when URL is set.
type Remote struct {
	URL   string `koanf:"url" yaml:"url"`     // Base URL of a remote any-rag instance; when set, commands run against it.
	Token string `koanf:"token" yaml:"token"` // Bearer token sent to the remote; normally set through ANY_RAG_REMOTE__TOKEN.
}

// Has reports whether the server runs role r.
func (s Server) Has(r Role) bool { return slices.Contains(s.Roles, string(r)) }

// Server configures the HTTP listener and the roles it serves.
type Server struct {
	Listen    string   `koanf:"listen" yaml:"listen"`         // HTTP listen address.
	Roles     []string `koanf:"roles" yaml:"roles"`           // Roles the server runs: api, mcp, ui, worker.
	PublicURL string   `koanf:"public_url" yaml:"public_url"` // Externally visible base URL, used in OAuth metadata and links.
	Metrics   Metrics  `koanf:"metrics" yaml:"metrics"`       // Prometheus /metrics endpoint (serve only).
}

// Metrics configures the unauthenticated Prometheus endpoint of serve.
type Metrics struct {
	Enabled bool   `koanf:"enabled" yaml:"enabled"` // Serve GET /metrics.
	Listen  string `koanf:"listen" yaml:"listen"`   // Separate listen address for /metrics; empty serves it on the main listener.
}

// Views configures the view endpoints of serve.
type Views struct {
	Listen string `koanf:"listen" yaml:"listen"` // Listen address of the view endpoints (JSON for the web pages' data, bearer authentication as /api/v1); empty turns them off.
}

// UI configures the web UI.
type UI struct {
	SessionKey string `koanf:"session_key" yaml:"session_key"` // Secret that seals UI sessions and cookies, at least 32 characters. How long a web login lasts is decided by the identity provider, not here.
}

// Queue configures the job workers.
type Queue struct {
	Workers     int           `koanf:"workers" yaml:"workers"`           // Concurrent job workers.
	Lease       time.Duration `koanf:"lease" yaml:"lease"`               // Job lease duration before another worker may retry it.
	MaxAttempts int           `koanf:"max_attempts" yaml:"max_attempts"` // Attempts before a failing job is marked dead (dead letter).
}

// Sync configures change-feed retention.
type Sync struct {
	TombstoneRetention time.Duration `koanf:"tombstone_retention" yaml:"tombstone_retention"` // How long deletion tombstones stay in the change feed.
}

// Models configures the local model cache.
type Models struct {
	CacheDir string `koanf:"cache_dir" yaml:"cache_dir"` // Directory for downloaded local models; the user cache dir when empty.
}

// Log configures the stderr logger.
type Log struct {
	Level  string `koanf:"level" yaml:"level"`   // Log level: debug, info, warn or error.
	Format string `koanf:"format" yaml:"format"` // Log format: text or json.
}

// Default returns the configuration used when nothing else is set.
func Default() Config {
	return Config{
		Database: Database{Driver: "sqlite", URL: "file:" + filepath.Join(dataDir(), "any-rag.db"), MaxConnections: 8, AcquireTimeout: 5 * time.Second},
		Search:   Search{Timeout: 10 * time.Second, MaxPerCaller: 3},
		Tenancy:  Tenancy{DefaultTenant: "default", Feed: Feed{Every: 30 * time.Second, Stale: 5 * time.Minute}},
		Local:    Local{Principal: Principal{Subject: "local", Groups: []string{"*"}}},
		Server:   Server{Listen: "127.0.0.1:7878", Roles: slices.Clone(roles), Metrics: Metrics{Enabled: true}},
		Queue:    Queue{Workers: 2, Lease: 60 * time.Second, MaxAttempts: 8},
		Sync:     Sync{TombstoneRetention: 2160 * time.Hour},
		Log:      Log{Level: "info", Format: "text"},
		Skills:   Skills{Instructions: true},
		Auth:     Auth{Claims: Claims{Groups: "groups"}},
		Views:    Views{Listen: "127.0.0.1:8081"},
		UI:       UI{SessionKey: varOpen + envSessionKey + "}"},
	}
}

func dataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return filepath.Join(home, ".local", "share", "any-rag")
}

const redacted = "***"

// Redacted returns a copy with secret values masked; the maps it masks are copied,
// other shared slices are not modified.
func (c Config) Redacted() Redacted {
	out := c
	out.Embedders = make(map[string]Embedder, len(c.Embedders))
	for k, e := range c.Embedders {
		if e.APIKey != "" {
			e.APIKey = redacted
		}
		e.BaseURL = redactURL(e.BaseURL)
		e.ExtraBody = maskValues(e.ExtraBody)
		out.Embedders[k] = e
	}
	if out.UI.SessionKey != "" {
		out.UI.SessionKey = redacted
	}
	out.Database.URL = redactURL(c.Database.URL)
	out.Remote.URL = redactURL(c.Remote.URL)
	if out.Remote.Token != "" {
		out.Remote.Token = redacted
	}
	return Redacted{cfg: out}
}

// maskValues copies m with every leaf value masked and the keys kept.
func maskValues(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if sub, ok := v.(map[string]any); ok {
			out[k] = maskValues(sub)
		} else {
			out[k] = redacted
		}
	}
	return out
}

// redactURL rebuilds its output from a whitelist: only the scheme and the host are
// copied; userinfo, path, query and fragment become fixed placeholders. Anything
// that does not parse as scheme://host (keyword DSNs, opaque URLs, scheme-less
// values) is fully masked, so no input shape can leak a secret.
func redactURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return redacted
	}
	var b strings.Builder
	b.WriteString(u.Scheme + "://")
	if u.User != nil {
		b.WriteString(redacted + "@")
	}
	b.WriteString(u.Host)
	switch u.Path {
	case "":
	case "/":
		b.WriteString("/")
	default:
		b.WriteString("/" + redacted)
	}
	if u.RawQuery != "" || u.ForceQuery {
		b.WriteString("?" + redacted)
	}
	// url.Parse leaves Fragment empty for a bare trailing "#", so look at the raw text.
	if strings.Contains(raw, "#") {
		b.WriteString("#" + redacted)
	}
	return b.String()
}

// Redacted is a secret-free view of a Config.
type Redacted struct{ cfg Config }

// String renders the redacted configuration as YAML.
func (r Redacted) String() string {
	b, err := yaml.Marshal(r.cfg)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

// Embedder kinds accepted in embedders.<name>.kind.
const (
	EmbedderKindOpenAI = "openai"
	EmbedderKindLocal  = "local"
)
