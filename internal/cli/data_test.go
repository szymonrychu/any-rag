package cli_test

import (
	"testing"

	"github.com/szymonrychu/any-rag/internal/cli"
)

func TestJobsListRejectsAnUnknownStatus(t *testing.T) {
	root := cli.NewRootCmd()
	root.SetArgs([]string{"jobs", "list", "--status", "finished", "--config", cfgFile(t, "log:\n  level: info\n")})
	if err := root.Execute(); cli.ExitCode(err) != cli.ExitUsage {
		t.Fatalf("err = %v, want usage error", err)
	}
}
