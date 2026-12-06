package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/cli"
)

// TestEveryCommandAnswersHelp covers AC4: it walks the real command tree and
// checks that every command, nested ones included, prints its own usage line
// and short description for --help. A command added later is covered with no
// edit here.
func TestEveryCommandAnswersHelp(t *testing.T) {
	var walk func(c *cobra.Command, path []string)
	count := 0
	walk = func(c *cobra.Command, path []string) {
		for _, sub := range c.Commands() {
			if sub.Name() == "help" || sub.Name() == "completion" {
				continue
			}
			p := append(append([]string{}, path...), sub.Name())
			count++
			t.Run(strings.Join(p, " "), func(t *testing.T) {
				var out bytes.Buffer
				root := cli.NewRootCmd()
				root.SetOut(&out)
				root.SetErr(&out)
				root.SetArgs(append(append([]string{}, p...), "--help"))
				if err := root.Execute(); err != nil {
					t.Fatalf("%s --help: %v", strings.Join(p, " "), err)
				}
				got := out.String()
				if want := "any-rag " + strings.Join(p, " "); !strings.Contains(got, want) {
					t.Fatalf("--help lacks the usage line %q:\n%s", want, got)
				}
				if sub.Short == "" {
					t.Fatalf("%s has no short description", strings.Join(p, " "))
				}
				desc := sub.Short
				if sub.Long != "" {
					desc = sub.Long
				}
				if !strings.Contains(got, desc) {
					t.Fatalf("--help lacks the description %q:\n%s", desc, got)
				}
			})
			walk(sub, p)
		}
	}
	walk(cli.NewRootCmd(), nil)
	if count < 17 {
		t.Fatalf("walked only %d commands; the tree looks truncated", count)
	}
}
