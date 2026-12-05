package config_test

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

	cfg, err := config.Load(config.Options{Path: path, Flags: flags})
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

	cfg, err := config.Load(config.Options{})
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
    api_key: "${RAG_TEST_KEY}"
    base_url: "${RAG_TEST_UNSET:-https://x.example.com}/v1"
ui:
  session_key: "${RAG_TEST_EMPTY:-fallback}"
`)
	cfg, err := config.Load(config.Options{Path: path})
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

func TestLoadRejectsUnknownKeyWithPath(t *testing.T) {
	path := writeYAML(t, "queue:\n  wrokers: 3\n")
	_, err := config.Load(config.Options{Path: path})
	if err == nil || !strings.Contains(err.Error(), "wrokers") {
		t.Fatalf("want unknown key error naming wrokers, got %v", err)
	}
}

func TestLoadRejectsMissingExplicitFile(t *testing.T) {
	if _, err := config.Load(config.Options{Path: filepath.Join(t.TempDir(), "nope.yaml")}); err == nil {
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
	_, err := config.Load(config.Options{Path: path})
	if err == nil {
		t.Fatal("want validation error")
	}
	for _, want := range []string{"database.driver", "log.level", "collections[0].embedder"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

func TestRedactedHidesSecrets(t *testing.T) {
	cfg := config.Default()
	cfg.Database.Driver = "postgres"
	cfg.Database.URL = "postgres://user:hunter2@db.example.com/rag"
	cfg.UI.SessionKey = "session-secret"
	cfg.Embedders = map[string]config.Embedder{"default": {Kind: "openai", APIKey: "sk-abc"}}

	out := cfg.Redacted()
	for _, leaked := range []string{"hunter2", "session-secret", "sk-abc"} {
		if strings.Contains(out.String(), leaked) {
			t.Errorf("redacted output leaks %q", leaked)
		}
	}
	if !strings.Contains(out.String(), "user") || !strings.Contains(out.String(), "db.example.com") {
		t.Errorf("redaction should keep non-secret URL parts: %s", out.String())
	}
	if cfg.UI.SessionKey != "session-secret" {
		t.Error("Redacted must not mutate the original")
	}
}

func TestLoadWarnsOnIgnoredEnvNamesWithoutValue(t *testing.T) {
	path := writeYAML(t, "embedders:\n  e:\n    kind: openai\n    model: m\n    api_key: ${ANY_RAG_KEY_SRC}\n")
	t.Setenv("ANY_RAG_LOG_LEVEL", "topsecretvalue")
	t.Setenv("ANY_RAG_UI_SESSION_KEY", "also-secret")
	t.Setenv("ANY_RAG_KEY_SRC", "src-secret")
	var buf bytes.Buffer
	newLogger := func(config.Log) *slog.Logger { return slog.New(slog.NewTextHandler(&buf, nil)) }

	if _, err := config.Load(config.Options{Path: path, NewLogger: newLogger}); err != nil {
		t.Fatalf("load: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "ANY_RAG_LOG_LEVEL") {
		t.Errorf("want warning naming ANY_RAG_LOG_LEVEL, got %q", out)
	}
	for _, bad := range []string{"topsecretvalue", "also-secret", "src-secret", "ANY_RAG_UI_SESSION_KEY", "ANY_RAG_KEY_SRC"} {
		if strings.Contains(out, bad) {
			t.Errorf("warning output contains %q: %q", bad, out)
		}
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
	_, err := config.Load(config.Options{Path: path})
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
	for _, want := range []string{"postgres://u:***@h.example.com/db", "token", "nested"} {
		if !strings.Contains(out, want) {
			t.Errorf("redacted output missing %q: %s", want, out)
		}
	}
	if cfg.Embedders["e"].ExtraBody["token"] != "bodysecret" {
		t.Error("Redacted must not mutate the original")
	}
}

func TestRedactURLMasksSecrets(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"unparseable", "postgres://u:p@%zz/db", "***"},
		{"query password", "postgres://h.example.com/db?sslmode=require&sslpassword=hunter2", "postgres://h.example.com/db?sslmode=require&sslpassword=***"},
		{"query token mixed case", "https://h.example.com/x?ApiToken=abc&a=b", "https://h.example.com/x?ApiToken=***&a=b"},
		{"userinfo and query", "postgres://u:pw@h.example.com/db?client_secret=s", "postgres://u:***@h.example.com/db?client_secret=***"},
		{"keyword dsn", "host=h.example.com user=u password=hunter2 dbname=d", "host=h.example.com user=u password=*** dbname=d"},
		{"keyword dsn quoted", "host=h password='a b' sslpassword=x", "host=h password=*** sslpassword=***"},
		{"plain url", "https://h.example.com/db", "https://h.example.com/db"},
		{"semicolon separator", "https://h.example.com/x?a=b;token=abc;c=d", "https://h.example.com/x?a=b;token=***;c=d"},
		{"mixed separators", "https://h.example.com/x?sig=1&a=b;auth=2", "https://h.example.com/x?sig=***&a=b;auth=***"},
		{"api_key query", "https://h.example.com/x?api_key=k1&apikey=k2&key=k3", "https://h.example.com/x?api_key=***&apikey=***&key=***"},
		{"escaped key name", "https://h.example.com/x?pass%77ord=zz", "https://h.example.com/x?pass%77ord=***"},
		{"username only userinfo", "https://TOKEN@h.example.com/x", "https://***@h.example.com/x"},
		{"dsn api key and auth", "host=h apikey=k1 auth=a1 sig=s1 user=u", "host=h apikey=*** auth=*** sig=*** user=u"},
	}
	for _, tc := range cases {
		cfg := config.Default()
		cfg.Database.URL = tc.in
		out := cfg.Redacted().String()
		if !strings.Contains(out, "url: "+tc.want) && !strings.Contains(out, "url: '"+tc.want+"'") && !strings.Contains(out, "url: \""+tc.want+"\"") {
			t.Errorf("%s: want url %q in:\n%s", tc.name, tc.want, out)
		}
	}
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
		cfg, err := config.Load(config.Options{Path: path, Flags: tc.flags})
		if err != nil {
			t.Fatalf("%s: load: %v", tc.name, err)
		}
		if cfg.Log.Level != tc.want {
			t.Errorf("%s: level = %q, want %q", tc.name, cfg.Log.Level, tc.want)
		}
	}
}

func TestLoadUnknownKeyErrorNamesFullPath(t *testing.T) {
	path := writeYAML(t, "queue:\n  wrokers: 3\n")
	_, err := config.Load(config.Options{Path: path})
	if err == nil || !strings.Contains(err.Error(), "queue.wrokers") {
		t.Fatalf("want error naming queue.wrokers, got %v", err)
	}
}

func TestValidateEmbedderErrorsAreDeterministic(t *testing.T) {
	cfg := config.Default()
	cfg.Embedders = map[string]config.Embedder{}
	for _, n := range []string{"d", "b", "e", "a", "c"} {
		cfg.Embedders[n] = config.Embedder{Kind: "bad"}
	}
	first := cfg.Validate().Error()
	for i := 0; i < 20; i++ {
		if got := cfg.Validate().Error(); got != first {
			t.Fatalf("validate output varies:\n%s\nvs\n%s", first, got)
		}
	}
}
