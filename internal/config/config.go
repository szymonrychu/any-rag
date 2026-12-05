// Package config defines the typed configuration, its loaders and validation.
package config

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the single source of truth for every setting.
type Config struct {
	Database    Database            `koanf:"database" yaml:"database"`
	Embedders   map[string]Embedder `koanf:"embedders" yaml:"embedders"`
	Collections []Collection        `koanf:"collections" yaml:"collections"`
	Access      Access              `koanf:"access" yaml:"access"`
	Auth        Auth                `koanf:"auth" yaml:"auth"`
	Tenancy     Tenancy             `koanf:"tenancy" yaml:"tenancy"`
	Local       Local               `koanf:"local" yaml:"local"`
	Remote      Remote              `koanf:"remote" yaml:"remote"`
	Server      Server              `koanf:"server" yaml:"server"`
	UI          UI                  `koanf:"ui" yaml:"ui"`
	Queue       Queue               `koanf:"queue" yaml:"queue"`
	Sync        Sync                `koanf:"sync" yaml:"sync"`
	Models      Models              `koanf:"models" yaml:"models"`
	Log         Log                 `koanf:"log" yaml:"log"`
}

// Database selects the store: sqlite or postgres.
type Database struct {
	Driver string `koanf:"driver" yaml:"driver"`
	URL    string `koanf:"url" yaml:"url"`
}

// Embedder describes one embedding model: kind openai or local.
type Embedder struct {
	Kind       string         `koanf:"kind" yaml:"kind"`
	BaseURL    string         `koanf:"base_url" yaml:"base_url"`
	Model      string         `koanf:"model" yaml:"model"`
	Dimensions int            `koanf:"dimensions" yaml:"dimensions"`
	APIKey     string         `koanf:"api_key" yaml:"api_key"`
	BatchSize  int            `koanf:"batch_size" yaml:"batch_size"`
	MaxTokens  int            `koanf:"max_tokens" yaml:"max_tokens"`
	ExtraBody  map[string]any `koanf:"extra_body" yaml:"extra_body"`
}

// Collection declares a named collection bound to an embedder.
type Collection struct {
	Name        string `koanf:"name" yaml:"name"`
	Embedder    string `koanf:"embedder" yaml:"embedder"`
	FTSLanguage string `koanf:"fts_language" yaml:"fts_language"`
}

// Access holds the admin groups and the path rules.
type Access struct {
	Admins []string     `koanf:"admins" yaml:"admins"`
	Rules  []AccessRule `koanf:"rules" yaml:"rules"`
}

// AccessRule grants read and write groups on a collection and path glob.
type AccessRule struct {
	Collection string   `koanf:"collection" yaml:"collection"`
	Path       string   `koanf:"path" yaml:"path"`
	Read       []string `koanf:"read" yaml:"read"`
	Write      []string `koanf:"write" yaml:"write"`
}

// Auth configures OIDC and claim mapping.
type Auth struct {
	OIDC   OIDC   `koanf:"oidc" yaml:"oidc"`
	Claims Claims `koanf:"claims" yaml:"claims"`
}

// OIDC identifies the identity provider.
type OIDC struct {
	Issuer   string `koanf:"issuer" yaml:"issuer"`
	Audience string `koanf:"audience" yaml:"audience"`
	ClientID string `koanf:"client_id" yaml:"client_id"`
}

// Claims names the token claims that carry groups and tenant.
type Claims struct {
	Groups string `koanf:"groups" yaml:"groups"`
	Tenant string `koanf:"tenant" yaml:"tenant"`
}

// Tenancy configures tenant derivation.
type Tenancy struct {
	DefaultTenant string `koanf:"default_tenant" yaml:"default_tenant"`
	RequireClaim  bool   `koanf:"require_claim" yaml:"require_claim"`
}

// Local is the identity used by local, unauthenticated commands.
type Local struct {
	Principal Principal `koanf:"principal" yaml:"principal"`
}

// Principal is a subject with group memberships.
type Principal struct {
	Subject string   `koanf:"subject" yaml:"subject"`
	Groups  []string `koanf:"groups" yaml:"groups"`
}

// Remote points the CLI at a remote instance when URL is set.
type Remote struct {
	URL string `koanf:"url" yaml:"url"`
}

// Server configures the HTTP listener and the roles it serves.
type Server struct {
	Listen    string   `koanf:"listen" yaml:"listen"`
	Roles     []string `koanf:"roles" yaml:"roles"`
	PublicURL string   `koanf:"public_url" yaml:"public_url"`
}

// UI configures the web UI.
type UI struct {
	SessionKey string `koanf:"session_key" yaml:"session_key"`
}

// Queue configures the job workers.
type Queue struct {
	Workers     int           `koanf:"workers" yaml:"workers"`
	Lease       time.Duration `koanf:"lease" yaml:"lease"`
	MaxAttempts int           `koanf:"max_attempts" yaml:"max_attempts"`
}

// Sync configures change-feed retention.
type Sync struct {
	TombstoneRetention time.Duration `koanf:"tombstone_retention" yaml:"tombstone_retention"`
}

// Models configures the local model cache.
type Models struct {
	CacheDir string `koanf:"cache_dir" yaml:"cache_dir"`
}

// Log configures the stderr logger.
type Log struct {
	Level  string `koanf:"level" yaml:"level"`
	Format string `koanf:"format" yaml:"format"`
}

// Default returns the configuration used when nothing else is set.
func Default() Config {
	return Config{
		Database: Database{Driver: "sqlite", URL: "file:" + filepath.Join(dataDir(), "any-rag.db")},
		Tenancy:  Tenancy{DefaultTenant: "default"},
		Local:    Local{Principal: Principal{Subject: "local", Groups: []string{"*"}}},
		Server:   Server{Listen: "127.0.0.1:7878", Roles: slices.Clone(roles)},
		Queue:    Queue{Workers: 2, Lease: 60 * time.Second, MaxAttempts: 8},
		Sync:     Sync{TombstoneRetention: 2160 * time.Hour},
		Log:      Log{Level: "info", Format: "text"},
		Auth:     Auth{Claims: Claims{Groups: "groups"}},
		UI:       UI{SessionKey: "${" + envSessionKey + "}"},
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

// dsnPairRe matches one key=value pair of a libpq keyword DSN; a quoted value may
// run unterminated to the end, so nothing after an opening quote survives.
var dsnPairRe = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*\s*=\s*)('(?:[^'\\]|\\.)*(?:'|$)|\S*)`)

// dsnStartRe recognises a keyword DSN: the value starts with key=value.
var dsnStartRe = regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_]*\s*=`)

// queryTokenRe splits a query into pairs and their "&" or ";" separators.
var queryTokenRe = regexp.MustCompile(`[^&;]+|[&;]`)

// redactURL masks structurally, not by key name. A value starting with key=value
// is a libpq keyword DSN and every value is masked. Anything else is parsed as a
// URL (scheme-less, scheme-relative and opaque forms included): the whole
// userinfo, every query value (keys kept) and the fragment are masked. The path
// is kept, so secrets must not be embedded in paths. An unparseable value is
// fully masked.
func redactURL(raw string) string {
	if dsnStartRe.MatchString(raw) {
		return dsnPairRe.ReplaceAllString(raw, "${1}"+redacted)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return redacted
	}
	hadUser := u.User != nil
	u.User = nil
	if i := strings.LastIndex(strings.SplitN(u.Opaque, "/", 2)[0], "@"); i >= 0 {
		u.Opaque = redacted + u.Opaque[i:]
	}
	if u.Fragment != "" {
		u.Fragment, u.RawFragment = redacted, ""
	}
	u.RawQuery = queryTokenRe.ReplaceAllStringFunc(u.RawQuery, func(p string) string {
		if rawKey, _, hasVal := strings.Cut(p, "="); hasVal {
			return rawKey + "=" + redacted
		}
		return p
	})
	out := u.String()
	if hadUser {
		i := strings.Index(out, "//")
		if i < 0 {
			return redacted
		}
		out = out[:i+2] + redacted + "@" + out[i+2:]
	}
	return out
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
