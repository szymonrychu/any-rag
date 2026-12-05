package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/version"
)

func TestVersionCommandPrintsInjectedFields(t *testing.T) {
	oldV, oldC, oldD := version.Version, version.Commit, version.Date
	t.Cleanup(func() { version.Version, version.Commit, version.Date = oldV, oldC, oldD })
	version.Version, version.Commit, version.Date = "1.2.3", "abc1234", "2026-01-02T03:04:05Z"

	var out bytes.Buffer
	root := cli.NewRootCmd()
	root.SetOut(&out)
	root.SetArgs([]string{"version"})
	if err := root.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	for _, want := range []string{"1.2.3", "abc1234", "2026-01-02T03:04:05Z"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q missing %q", out.String(), want)
		}
	}
}
