package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/cli"
)

// TestEveryCommandAnswersHelp covers AC4: each subcommand the acceptance
// criteria name exists and prints its usage for --help.
func TestEveryCommandAnswersHelp(t *testing.T) {
	for _, name := range []string{
		"collections", "ingest", "search", "get", "delete", "jobs", "export", "import",
		"push", "pull", "login", "serve", "mcp", "ui", "models", "config", "version",
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			root := cli.NewRootCmd()
			root.SetOut(&out)
			root.SetErr(&out)
			root.SetArgs([]string{name, "--help"})
			if err := root.Execute(); err != nil {
				t.Fatalf("%s --help: %v", name, err)
			}
			if !strings.Contains(out.String(), "Usage:\n  any-rag "+name) {
				t.Fatalf("%s --help printed no usage of %s:\n%s", name, name, out.String())
			}
		})
	}
}
