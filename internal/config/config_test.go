package config_test

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/config"
)

func writeYAML(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "any-rag.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadPrecedenceDefaultsYAMLEnvFlags(t *testing.T) {
	path := writeYAML(t, "log:\n  level: warn\n  format: json\nqueue:\n  workers: 5\n")
	t.Setenv("ANY_RAG_LOG__LEVEL", "error")
	flags := map[string]string{"log-format": "text"}

	cfg, _, err := config.Load(config.Options{Path: path, Flags: flags})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Log.Level != "error" {
		t.Errorf("env should beat yaml: level = %q", cfg.Log.Level)
	}
	if cfg.Log.Format != "text" {
		t.Errorf("flag should beat yaml: format = %q", cfg.Log.Format)
	}
	if cfg.Queue.Workers != 5 {
		t.Errorf("yaml should beat defaults: workers = %d", cfg.Queue.Workers)
	}
	if cfg.Queue.MaxAttempts != 8 {
		t.Errorf("default kept: max_attempts = %d", cfg.Queue.MaxAttempts)
	}
}

func TestLoadEnvConfigPathAndTypedValues(t *testing.T) {
	path := writeYAML(t, "log:\n  level: warn\n")
	t.Setenv("ANY_RAG_CONFIG", path)
	t.Setenv("ANY_RAG_QUEUE__LEASE", "90s")
	t.Setenv("ANY_RAG_SERVER__ROLES", "api,mcp")

	cfg, _, err := config.Load(config.Options{})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Log.Level != "warn" {
		t.Errorf("ANY_RAG_CONFIG not used: level = %q", cfg.Log.Level)
	}
	if cfg.Queue.Lease.Seconds() != 90 {
		t.Errorf("lease = %v", cfg.Queue.Lease)
	}
	if len(cfg.Server.Roles) != 2 || cfg.Server.Roles[1] != "mcp" {
		t.Errorf("roles = %v", cfg.Server.Roles)
	}
}

func TestLoadExpandsVariablesInYAMLStrings(t *testing.T) {
	t.Setenv("RAG_TEST_KEY", "s3cret")
	t.Setenv("RAG_TEST_EMPTY", "")
	path := writeYAML(t, `
embedders:
  default:
    kind: openai
    model: m
    dimensions: 2
    api_key: "${RAG_TEST_KEY}"
    base_url: "${RAG_TEST_UNSET:-https://x.example.com}/v1"
ui:
  session_key: "${RAG_TEST_EMPTY:-fallback}"
`)
	cfg, _, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	e := cfg.Embedders["default"]
	if e.APIKey != "s3cret" {
		t.Errorf("api_key = %q", e.APIKey)
	}
	if e.BaseURL != "https://x.example.com/v1" {
		t.Errorf("base_url = %q", e.BaseURL)
	}
	if cfg.UI.SessionKey != "fallback" {
		t.Errorf("default for empty var: session_key = %q", cfg.UI.SessionKey)
	}
}

func TestLoadSessionKeyDefaultsToEnvVariable(t *testing.T) {
	t.Setenv("ANY_RAG_UI_SESSION_KEY", "from-env")
	cfg, _, err := config.Load(config.Options{Path: writeYAML(t, "log:\n  level: warn\n")})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.UI.SessionKey != "from-env" {
		t.Errorf("session_key = %q, want the ANY_RAG_UI_SESSION_KEY value", cfg.UI.SessionKey)
	}
}

func TestLoadDecodeErrorDoesNotEchoValue(t *testing.T) {
	for name, tc := range map[string]struct{ env, val string }{
		"string for int":     {"ANY_RAG_QUEUE__WORKERS", "SECRET"},
		"fractional for int": {"ANY_RAG_QUEUE__WORKERS", "7.31"},
		"string for bool":    {"ANY_RAG_AUTH__REQUIRE_CLAIM", "SECRET"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(tc.env, tc.val)
			_, _, err := config.Load(config.Options{Path: writeYAML(t, "log:\n  level: warn\n")})
			if err == nil {
				t.Fatal("want a decode error")
			}
			if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "7.31") {
				t.Errorf("error echoes the raw value: %v", err)
			}
		})
	}
}

func TestLoadRejectsMissingExplicitFile(t *testing.T) {
	if _, _, err := config.Load(config.Options{Path: filepath.Join(t.TempDir(), "nope.yaml")}); err == nil {
		t.Fatal("want error for missing explicit config file")
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	path := writeYAML(t, `
database:
  driver: mysql
log:
  level: loud
collections:
  - name: docs
    embedder: ghost
`)
	_, _, err := config.Load(config.Options{Path: path})
	if err == nil {
		t.Fatal("want validation error")
	}
	for _, want := range []string{"database.driver", "log.level", "collections[0].embedder"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

func TestSessionTTLDefaultAndBounds(t *testing.T) {
	cfg, _, err := config.Load(config.Options{Path: writeYAML(t, "log:\n  level: warn\n")})
	if err != nil || cfg.UI.SessionTTL != 8*time.Hour {
		t.Fatalf("default session_ttl = %v, %v; want 8h", cfg.UI.SessionTTL, err)
	}
	for _, v := range []string{"5m", "90m", "24h"} {
		if _, _, err = config.Load(config.Options{Path: writeYAML(t, "ui:\n  session_ttl: "+v+"\n")}); err != nil {
			t.Errorf("session_ttl %s rejected: %v", v, err)
		}
	}
	for _, v := range []string{"4m59s", "24h1s", "0s", "1m", "soon"} {
		_, _, err = config.Load(config.Options{Path: writeYAML(t, "ui:\n  session_ttl: "+v+"\n")})
		if err == nil || !strings.Contains(err.Error(), "session_ttl") {
			t.Errorf("session_ttl %s: error %v, want one naming ui.session_ttl", v, err)
		}
	}
	_, _, err = config.Load(config.Options{Path: writeYAML(t, "ui:\n  session_ttl: 1m\n")})
	if err == nil || !strings.Contains(err.Error(), "between 5m and 24h") {
		t.Errorf("message = %v, want it to name the bounds", err)
	}
	t.Setenv("ANY_RAG_UI__SESSION_TTL", "30m")
	if cfg, _, err = config.Load(config.Options{}); err != nil || cfg.UI.SessionTTL != 30*time.Minute {
		t.Errorf("env session_ttl = %v, %v; want 30m", cfg.UI.SessionTTL, err)
	}
}

func TestRedactedHidesSecrets(t *testing.T) {
	cfg := config.Default()
	cfg.Database.Driver = "postgres"
	cfg.Database.URL = "postgres://user:hunter2@db.example.com/rag"
	cfg.UI.SessionKey = "session-secret"
	cfg.Remote.Token = "remote-bearer"
	cfg.Embedders = map[string]config.Embedder{"default": {Kind: "openai", APIKey: "sk-abc"}}

	out := cfg.Redacted()
	for _, leaked := range []string{"hunter2", "session-secret", "sk-abc", "remote-bearer"} {
		if strings.Contains(out.String(), leaked) {
			t.Errorf("redacted output leaks %q", leaked)
		}
	}
	if !strings.Contains(out.String(), "db.example.com") {
		t.Errorf("redaction should keep non-secret URL parts: %s", out.String())
	}
	if cfg.UI.SessionKey != "session-secret" {
		t.Error("Redacted must not mutate the original")
	}
}

func TestLoadReturnsIgnoredEnvNamesWithoutValues(t *testing.T) {
	path := writeYAML(t, "embedders:\n  e:\n    kind: openai\n    model: m\n    dimensions: 2\n    api_key: ${ANY_RAG_KEY_SRC}\n")
	t.Setenv("ANY_RAG_LOG_LEVEL", "topsecretvalue")
	t.Setenv("ANY_RAG_A_TYPO", "x")
	t.Setenv("ANY_RAG_UI_SESSION_KEY", "also-secret")
	t.Setenv("ANY_RAG_KEY_SRC", "src-secret")

	_, ignored, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if want := []string{"ANY_RAG_A_TYPO", "ANY_RAG_LOG_LEVEL"}; !slices.Equal(ignored, want) {
		t.Errorf("ignored = %v, want %v", ignored, want)
	}
}

func TestValidateRejectsNonLowercaseNames(t *testing.T) {
	path := writeYAML(t, `
embedders:
  Big:
    kind: openai
    model: m
collections:
  - name: Docs
    embedder: Big
`)
	_, _, err := config.Load(config.Options{Path: path})
	if err == nil {
		t.Fatal("want validation error")
	}
	for _, want := range []string{"embedders.Big", "collections[0].name", "[a-z0-9_-]"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

func TestRedactedMasksExtraBodyAndURLPasswords(t *testing.T) {
	cfg := config.Default()
	cfg.Database.URL = "postgres://u:dbpass@h.example.com/db"
	cfg.Remote.URL = "https://u:rempass@r.example.com"
	cfg.Embedders = map[string]config.Embedder{"e": {
		Kind:      "openai",
		BaseURL:   "https://k:basepass@api.example.com/v1",
		ExtraBody: map[string]any{"token": "bodysecret", "nested": map[string]any{"x": "deepsecret"}},
	}}
	out := cfg.Redacted().String()
	for _, leaked := range []string{"dbpass", "rempass", "basepass", "bodysecret", "deepsecret"} {
		if strings.Contains(out, leaked) {
			t.Errorf("redacted output leaks %q: %s", leaked, out)
		}
	}
	for _, want := range []string{"postgres://***@h.example.com/***", "token", "nested"} {
		if !strings.Contains(out, want) {
			t.Errorf("redacted output missing %q: %s", want, out)
		}
	}
	if cfg.Embedders["e"].ExtraBody["token"] != "bodysecret" {
		t.Error("Redacted must not mutate the original")
	}
}

func TestRedactURLKeepsOnlySchemeAndHost(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"unparseable", "postgres://u:p@%zz/db", "***"},
		{"userinfo with password", "postgres://u:pw@h.example.com/db", "postgres://***@h.example.com/***"},
		{"username only userinfo", "https://TOKEN@h.example.com/x", "https://***@h.example.com/***"},
		{"query masked", "postgres://h.example.com/db?sslmode=require&a=b", "postgres://h.example.com/***?***"},
		{"fragment masked", "https://h.example.com/x#tok3n", "https://h.example.com/***#***"},
		{"empty fragment marker", "https://h.example.com#", "https://h.example.com#***"},
		{"force query", "https://h.example.com?", "https://h.example.com?***"},
		{"root path kept", "https://h.example.com/", "https://h.example.com/"},
		{"no path", "https://h.example.com", "https://h.example.com"},
		{"ipv6 host", "postgres://u:p@[::1]:5432/db?x=s", "postgres://***@[::1]:5432/***?***"},
		{"leading whitespace", " //u:SECRET@h/db", "***"},
		{"surrounding whitespace trimmed", "  https://h.example.com/  ", "https://h.example.com/"},
		{"keyword dsn", "host=h.example.com user=u password=hunter2 dbname=d", "***"},
		{"keyword dsn quoted", "password='x SECRET=1'", "***"},
		{"keyword dsn escaped space", `password=a\ SECRET=1`, "***"},
		{"keyword dsn spaced value", "host=h password=pa ss=word", "***"},
		{"single slash", "postgres:/u:SECRET@h/db", "***"},
		{"missing colon", "postgres//u:SECRET@h/db", "***"},
		{"no scheme userinfo", "u@h/db", "***"},
		{"schemeless query", "a.db?_key=SECRET", "***"},
		{"scheme-relative", "//u:SECRET@h/db?x=y", "***"},
		{"opaque file url", "file:/x/a.db?_key=SECRET", "***"},
		{"opaque", "https:h:SECRET", "***"},
		{"query only", "?password=SEC;RET", "***"},
		{"opaque userinfo", "postgres:u:SECRET@h/db", "***"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Database.URL = tc.in
			out := cfg.Redacted().String()
			if strings.Contains(out, "SECRET") || strings.Contains(out, "hunter2") {
				t.Errorf("leaks a secret:\n%s", out)
			}
			if !strings.Contains(out, "url: "+tc.want+"\n") && !strings.Contains(out, "url: '"+tc.want+"'") && !strings.Contains(out, "url: \""+tc.want+"\"") {
				t.Errorf("want url %q in:\n%s", tc.want, out)
			}
		})
	}
}

// FuzzRedactURL plants a token anywhere in a URL-like string; unless the token
// lands in the scheme or host, the redacted output must never contain it.
func FuzzRedactURL(f *testing.F) {
	for _, s := range []string{
		"postgres://u:", "postgres://h/", "file:/x/a.db?_key=", "password='", "//u:",
		"https:h:", "?password=", "u@h/", "postgres:/u:", "host=h password=", " //u:",
	} {
		f.Add(s, "@h/db?x=y#z")
		f.Add(s, "")
	}
	const token = "SECRETTOKEN"
	f.Fuzz(func(t *testing.T, pre, post string) {
		in := pre + token + post
		if u, err := url.Parse(strings.TrimSpace(in)); err == nil &&
			strings.Contains(strings.ToLower(u.Scheme+u.Host), strings.ToLower(token)) {
			t.Skip()
		}
		cfg := config.Default()
		cfg.Database.URL = in
		cfg.Remote.URL = in
		cfg.Embedders = map[string]config.Embedder{"e": {BaseURL: in}}
		if out := cfg.Redacted().String(); strings.Contains(out, token) {
			t.Fatalf("input %q leaks the token:\n%s", in, out)
		}
	})
}

func TestLoadEnvBeatsFileAndFlagBeatsEnvForSameKey(t *testing.T) {
	path := writeYAML(t, "log:\n  level: warn\n")
	t.Setenv("ANY_RAG_LOG__LEVEL", "error")
	cases := []struct {
		name  string
		flags map[string]string
		want  string
	}{
		{"env only", nil, "error"},
		{"flag beats env", map[string]string{"log-level": "debug"}, "debug"},
	}
	for _, tc := range cases {
		cfg, _, err := config.Load(config.Options{Path: path, Flags: tc.flags})
		if err != nil {
			t.Fatalf("%s: load: %v", tc.name, err)
		}
		if cfg.Log.Level != tc.want {
			t.Errorf("%s: level = %q, want %q", tc.name, cfg.Log.Level, tc.want)
		}
	}
}

func TestValidateEmbedderErrorsAreSortedByName(t *testing.T) {
	cfg := config.Default()
	cfg.Embedders = map[string]config.Embedder{}
	for _, n := range []string{"d", "b", "e", "a", "c"} {
		cfg.Embedders[n] = config.Embedder{Kind: "bad"}
	}
	for i := 0; i < 20; i++ {
		var got []string
		for _, line := range strings.Split(cfg.Validate().Error(), "\n") {
			if strings.Contains(line, ".kind:") {
				got = append(got, line)
			}
		}
		if len(got) != 5 || !slices.IsSorted(got) {
			t.Fatalf("kind errors not in sorted order: %q", got)
		}
	}
}

func TestLoadStrictTypes(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		env     map[string]string
		wantErr string
		check   func(*testing.T, *config.Config)
	}{
		{name: "fractional yaml number for int", yaml: "queue:\n  workers: 3.7\n", wantErr: "queue.workers"},
		{name: "yaml number for string", yaml: "log:\n  level: 5\n", wantErr: "log.level"},
		{name: "env string for int", env: map[string]string{"ANY_RAG_QUEUE__WORKERS": "7"},
			check: func(t *testing.T, c *config.Config) {
				if c.Queue.Workers != 7 {
					t.Errorf("workers = %d", c.Queue.Workers)
				}
			}},
		{name: "env fractional for int", env: map[string]string{"ANY_RAG_QUEUE__WORKERS": "3.7"}, wantErr: "queue.workers"},
		{name: "env string for bool", yaml: "auth:\n  claims:\n    tenant: org\n", env: map[string]string{"ANY_RAG_TENANCY__REQUIRE_CLAIM": "true"},
			check: func(t *testing.T, c *config.Config) {
				if !c.Tenancy.RequireClaim {
					t.Error("require_claim not true")
				}
			}},
		{name: "env bad bool", env: map[string]string{"ANY_RAG_TENANCY__REQUIRE_CLAIM": "maybe"}, wantErr: "tenancy.require_claim"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			path := writeYAML(t, tc.yaml)
			cfg, _, err := config.Load(config.Options{Path: path})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			tc.check(t, cfg)
		})
	}
}

func TestLoadUnknownKeyPaths(t *testing.T) {
	cases := []struct{ name, yaml, want string }{
		{"top level", "wrokers: 1\n", "wrokers"},
		{"nested struct", "queue:\n  wrokers: 3\n", "queue.wrokers"},
		{"under embedders map", "embedders:\n  default:\n    kind: openai\n    model: m\n    dimensions: 2\n    typo: 1\n", "embedders[default].typo"},
		{"digit-leading map key", "embedders:\n  \"1x\":\n    kind: openai\n    model: m\n    dimensions: 2\n    typo: 1\n", "embedders[1x].typo"},
		{"under collections list", "collections:\n  - name: a\n    embedder: e\n    typo: 1\n", "collections[0].typo"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := config.Load(config.Options{Path: writeYAML(t, tc.yaml)})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error naming %q, got %v", tc.want, err)
			}
		})
	}
}

func TestValidateRequiresPositiveDimensionsForOpenAI(t *testing.T) {
	cases := []struct {
		name    string
		e       config.Embedder
		wantErr string
	}{
		{"openai zero", config.Embedder{Kind: "openai", Model: "m"}, "embedders.x.dimensions"},
		{"openai negative", config.Embedder{Kind: "openai", Model: "m", Dimensions: -1}, "embedders.x.dimensions"},
		{"openai ok", config.Embedder{Kind: "openai", Model: "m", Dimensions: 8}, ""},
		{"local zero", config.Embedder{Kind: "local", Model: "m"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Embedders = map[string]config.Embedder{"x": tc.e}
			err := cfg.Validate()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error %v, want mention of %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateRejectsReservedWildcardGroup(t *testing.T) {
	for name, a := range map[string]config.Access{
		"admins": {Admins: []string{"*"}},
		"read":   {Rules: []config.AccessRule{{Collection: "*", Path: "**", Read: []string{"*"}}}},
		"write":  {Rules: []config.AccessRule{{Collection: "*", Path: "**", Write: []string{"*"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Access = a
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "access.") {
				t.Fatalf("error %v, want an access error", err)
			}
		})
	}
}

func TestValidateRejectsMalformedAccessGlob(t *testing.T) {
	cfg := config.Default()
	cfg.Access.Rules = []config.AccessRule{{Collection: "*", Path: "docs/[x"}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "access.rules[0]") {
		t.Fatalf("error %v, want mention of access.rules[0]", err)
	}
}

func TestValidateRejectsInvalidSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		mut  func(*config.Config)
		want string
	}{
		"require claim without one": {func(c *config.Config) { c.Tenancy.RequireClaim = true }, "tenancy.require_claim"},
		"plain http issuer off loopback": {func(c *config.Config) {
			c.Auth.OIDC.Issuer = "http://idp.example.com"
		}, "auth.oidc.issuer"},
		"groups_map to the wildcard":   {func(c *config.Config) { c.Auth.Claims.GroupsMap = map[string]string{"idp-all": "*"} }, "auth.claims.groups_map"},
		"groups_map to an empty group": {func(c *config.Config) { c.Auth.Claims.GroupsMap = map[string]string{"idp-x": ""} }, "auth.claims.groups_map"},
		"meta field bad name":          {func(c *config.Config) { c.Meta.Fields = []config.MetaField{{Name: "Bad Name"}} }, "meta.fields[0].name"},
		"meta field duplicate":         {func(c *config.Config) { c.Meta.Fields = []config.MetaField{{Name: "a"}, {Name: "a"}} }, "meta.fields[1].name"},
		"meta field bad pattern":       {func(c *config.Config) { c.Meta.Fields = []config.MetaField{{Name: "a", Pattern: "("}} }, "meta.fields[0].pattern"},
		"meta field bad collection":    {func(c *config.Config) { c.Meta.Fields = []config.MetaField{{Name: "a", Collections: []string{"["}}} }, "meta.fields[0].collections"},
		"zero tombstone retention":     {func(c *config.Config) { c.Sync.TombstoneRetention = 0 }, "sync.tombstone_retention"},
		"negative tombstone retention": {func(c *config.Config) { c.Sync.TombstoneRetention = -time.Hour }, "sync.tombstone_retention"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.Default()
			tc.mut(&cfg)
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want mention of %s", err, tc.want)
			}
		})
	}
}

// A client-only config (issuer, client_id, remote.url) is valid for every
// command; the server-side OIDC rules bite only when serving (decision 1241).
func TestServerOIDCRulesApplyOnlyWhenServing(t *testing.T) {
	cliOnly := func() config.Config {
		c := config.Default()
		c.Auth.OIDC.Issuer, c.Auth.OIDC.ClientID, c.Remote.URL = "https://idp.example.com", "any-rag-cli", "https://rag.example.com"
		c.UI.SessionKey = ""
		return c
	}
	if err := cliOnly().Validate(); err != nil {
		t.Fatalf("client-only config: Validate = %v", err)
	}
	for name, tc := range map[string]struct {
		mut  func(*config.Config)
		want string
	}{
		"no audience": {func(c *config.Config) {
			c.Server.PublicURL, c.Server.Roles = "https://rag.example.com", []string{"api"}
		}, "auth.oidc.audience"},
		"no public url": {func(c *config.Config) { c.Auth.OIDC.Audience, c.Server.Roles = "any-rag", []string{"api"} }, "server.public_url"},
		"ui without client id": {func(c *config.Config) {
			c.Auth.OIDC.Audience, c.Server.PublicURL, c.Auth.OIDC.ClientID, c.UI.SessionKey = "any-rag", "https://rag.example.com", "", strings.Repeat("k", 32)
		}, "auth.oidc.client_id"},
		"ui with a short session key": {func(c *config.Config) {
			c.Auth.OIDC.Audience, c.Server.PublicURL, c.UI.SessionKey = "any-rag", "https://rag.example.com", "short"
		}, "ui.session_key"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := cliOnly()
			tc.mut(&cfg)
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate = %v, want nil (server-only rule)", err)
			}
			if err := cfg.ValidateServe(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateServe = %v, want mention of %s", err, tc.want)
			}
		})
	}
	full := cliOnly()
	full.Auth.OIDC.Audience, full.Server.PublicURL, full.UI.SessionKey = "any-rag", "https://rag.example.com", strings.Repeat("k", 32)
	if err := full.ValidateServe(); err != nil {
		t.Fatalf("complete server config: ValidateServe = %v", err)
	}
}

func TestValidateRejectsMalformedDefaultTenant(t *testing.T) {
	for name, tenant := range map[string]string{
		"empty":           "",
		"uppercase":       "Acme",
		"path characters": "a/../b",
		"over 64":         strings.Repeat("a", 65),
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Tenancy.DefaultTenant = tenant
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "tenancy.default_tenant") {
				t.Fatalf("error %v, want mention of tenancy.default_tenant", err)
			}
		})
	}
	cfg := config.Default()
	cfg.Tenancy.DefaultTenant = strings.Repeat("a", 64)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("64-character default tenant: %v", err)
	}
}

func TestValidateTenancyTenants(t *testing.T) {
	ok := func() config.Config {
		cfg := config.Default()
		cfg.Tenancy.Tenants = []config.TenantConfig{
			{Name: "acme", Groups: []string{"acme-staff"}},
			{Name: "globex", Groups: []string{"g1", "g2"}, Access: config.Access{Admins: []string{"g1"}}},
		}
		return cfg
	}
	if err := ok().Validate(); err != nil {
		t.Fatalf("valid tenants: %v", err)
	}
	for name, tc := range map[string]struct {
		mutate func(*config.Config)
		want   string
	}{
		"bad name":       {func(c *config.Config) { c.Tenancy.Tenants[0].Name = "Acme" }, "tenancy.tenants[0].name"},
		"duplicate name": {func(c *config.Config) { c.Tenancy.Tenants[1].Name = "acme" }, "tenancy.tenants[1].name"},
		"no groups":      {func(c *config.Config) { c.Tenancy.Tenants[0].Groups = nil }, "tenancy.tenants[0].groups"},
		"wildcard group": {func(c *config.Config) { c.Tenancy.Tenants[1].Groups = []string{"g1", "*"} }, "tenancy.tenants[1].groups"},
		"claim tenant":   {func(c *config.Config) { c.Auth.Claims.Tenant = "org" }, "auth.claims.tenant"},
		"require claim":  {func(c *config.Config) { c.Tenancy.RequireClaim = true }, "tenancy.require_claim"},
		"bad access": {func(c *config.Config) {
			c.Tenancy.Tenants[1].Access.Rules = []config.AccessRule{{Collection: "*", Path: "docs/[x"}}
		}, "tenancy.tenants[1].access"},
		"wildcard admin": {func(c *config.Config) { c.Tenancy.Tenants[0].Access.Admins = []string{"*"} }, "tenancy.tenants[0].access"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := ok()
			tc.mutate(&cfg)
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want mention of %s", err, tc.want)
			}
		})
	}
}
