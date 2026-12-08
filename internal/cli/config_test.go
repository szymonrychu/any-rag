package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/config"
)

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	root := cli.NewRootCmd()
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func cfgFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConfigValidateInvalidExitsConfigCode(t *testing.T) {
	_, err := runCLI(t, "config", "validate", "--config", cfgFile(t, "log:\n  level: loud\n"))
	if got := cli.ExitCode(err); got != 78 {
		t.Fatalf("exit code = %d (err %v), want 78", got, err)
	}
}

func TestConfigValidateValidSucceeds(t *testing.T) {
	if _, err := runCLI(t, "config", "validate", "--config", cfgFile(t, "log:\n  level: debug\n")); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestConfigShowRedactsSecrets(t *testing.T) {
	path := cfgFile(t, "ui:\n  session_key: topsecret\nlog:\n  level: debug\n")
	out, err := runCLI(t, "config", "show", "--config", path)
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	if strings.Contains(out, "topsecret") {
		t.Errorf("show leaks secret: %s", out)
	}
	if !strings.Contains(out, "level: debug") {
		t.Errorf("show should print effective values: %s", out)
	}
}

func TestConfigShowListsMergedFilesOnStderr(t *testing.T) {
	extra := t.TempDir()
	if err := os.WriteFile(filepath.Join(extra, "config.yaml"), []byte("log:\n  level: warn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANY_RAG_DIR", extra)
	explicit := cfgFile(t, "log:\n  format: json\n")
	var stdout, stderr bytes.Buffer
	root := cli.NewRootCmd()
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"config", "show", "--config", explicit})
	if err := root.Execute(); err != nil {
		t.Fatalf("show: %v", err)
	}
	for _, p := range []string{filepath.Join(extra, "config.yaml"), explicit} {
		if !strings.Contains(stderr.String(), "config file: "+p) {
			t.Errorf("stderr should list %s: %q", p, stderr.String())
		}
	}
	if strings.Contains(stdout.String(), "config file:") {
		t.Errorf("file list must stay off stdout: %q", stdout.String())
	}
}

func TestFlagOverridesConfigFile(t *testing.T) {
	out, err := runCLI(t, "config", "show", "--config", cfgFile(t, "log:\n  level: warn\n"), "--log-level", "error")
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	if !strings.Contains(out, "level: error") {
		t.Errorf("flag should win: %s", out)
	}
}

func TestNewLoggerHidesRecordsBelowLevelAndHonoursFormat(t *testing.T) {
	cases := []struct {
		name, level, format string
		wantShown           string
	}{
		{"json at warn", "warn", "json", `"msg":"shown"`},
		{"text at warn", "warn", "text", `msg=shown`},
		{"unknown level falls back to info", "loud", "json", `"msg":"shown"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l := cli.NewLogger(&buf, tc.level, tc.format)
			l.Debug("hidden")
			l.Warn("shown")
			if strings.Contains(buf.String(), "hidden") || !strings.Contains(buf.String(), tc.wantShown) {
				t.Errorf("logger output: %q", buf.String())
			}
		})
	}
}

func TestConfigErrorsExitConfigCode(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"unknown key", []string{"config", "validate", "--config", cfgFile(t, "queue:\n  wrokers: 3\n")}},
		{"missing config file", []string{"config", "validate", "--config", filepath.Join(t.TempDir(), "nope.yaml")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runCLI(t, tc.args...)
			if got := cli.ExitCode(err); got != 78 {
				t.Errorf("exit code = %d (err %v), want 78", got, err)
			}
		})
	}
}

func TestInvalidConfigSentinelExitsConfigCode(t *testing.T) {
	sentinel := fmt.Errorf("embedder %q: %w: dimensions mismatch", "mini", config.ErrInvalid)
	for name, err := range map[string]error{
		"wrapped sentinel":         sentinel,
		"usage error wrapping it":  &cli.UsageError{Err: sentinel},
		"config error of any kind": &cli.ConfigError{Err: errors.New("bad yaml")},
	} {
		t.Run(name, func(t *testing.T) {
			if got := cli.ExitCode(err); got != cli.ExitConfig {
				t.Errorf("exit code = %d, want %d", got, cli.ExitConfig)
			}
		})
	}
}

func TestIgnoredEnvWarningFollowsLogFlags(t *testing.T) {
	t.Setenv("ANY_RAG_LOG_LEVEL", "x")
	path := cfgFile(t, "log:\n  level: debug\n")
	cases := []struct {
		name     string
		args     []string
		contains string
		silent   bool
	}{
		{"json format", []string{"--log-format", "json"}, `"msg":"ignoring ENV variable`, false},
		{"level error hides warning", []string{"--log-level", "error"}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runCLI(t, append([]string{"config", "validate", "--config", path}, tc.args...)...)
			if err != nil {
				t.Fatalf("validate: %v", err)
			}
			if tc.silent && strings.Contains(out, "ignoring ENV") {
				t.Errorf("warning should be hidden: %s", out)
			}
			if !tc.silent && !strings.Contains(out, tc.contains) {
				t.Errorf("want %q in %s", tc.contains, out)
			}
		})
	}
}

func TestConfigSchemaPrintsJSONSchemaWithDescriptions(t *testing.T) {
	out, err := runCLI(t, "config", "schema")
	if err != nil {
		t.Fatalf("schema: %v", err)
	}
	var doc struct {
		Defs map[string]struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}
	if doc.Defs["Log"].Properties["level"].Description == "" {
		t.Errorf("log.level has no description in schema: %s", out)
	}
}
