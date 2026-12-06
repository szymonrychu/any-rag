package cli_test

import (
	"testing"

	"github.com/szymonrychu/any-rag/internal/cli"
)

func TestSearchRejectsABlankQueryAsUsage(t *testing.T) {
	for _, q := range []string{"", "   "} {
		root := cli.NewRootCmd()
		root.SetArgs([]string{"search", q, "--config", cfgFile(t, "log:\n  level: info\n")})
		if err := root.Execute(); cli.ExitCode(err) != cli.ExitUsage {
			t.Fatalf("query %q: err = %v, want usage error", q, err)
		}
	}
}

func TestJobsListRejectsAnUnknownStatus(t *testing.T) {
	root := cli.NewRootCmd()
	root.SetArgs([]string{"jobs", "list", "--status", "finished", "--config", cfgFile(t, "log:\n  level: info\n")})
	if err := root.Execute(); cli.ExitCode(err) != cli.ExitUsage {
		t.Fatalf("err = %v, want usage error", err)
	}
}
