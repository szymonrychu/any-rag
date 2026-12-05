package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/cli"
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

func TestFlagOverridesConfigFile(t *testing.T) {
	out, err := runCLI(t, "config", "show", "--config", cfgFile(t, "log:\n  level: warn\n"), "--log-level", "error")
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	if !strings.Contains(out, "level: error") {
		t.Errorf("flag should win: %s", out)
	}
}

func TestLoggerWritesToStderrAtConfiguredLevel(t *testing.T) {
	var buf bytes.Buffer
	l := cli.NewLogger(&buf, "warn", "json")
	l.Info("hidden")
	l.Warn("shown")
	if strings.Contains(buf.String(), "hidden") || !strings.Contains(buf.String(), `"msg":"shown"`) {
		t.Errorf("logger output: %q", buf.String())
	}
}
