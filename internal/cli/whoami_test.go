package cli_test

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/szymonrychu/any-rag/internal/cli"
)

func TestWhoamiPrintsTheLocalPrincipal(t *testing.T) {
	var out bytes.Buffer
	root := cli.NewRootCmd()
	root.SetOut(&out)
	root.SetArgs([]string{"whoami", "--config", cfgFile(t, "local:\n  principal:\n    subject: alice\n    groups: [eng]\n"),
		"--database-url", "file:" + filepath.Join(t.TempDir(), "a.db")})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	var who struct {
		Subject  string   `json:"subject"`
		TenantID string   `json:"tenant_id"`
		Groups   []string `json:"groups"`
	}
	if err := json.Unmarshal(out.Bytes(), &who); err != nil || who.Subject != "alice" || who.TenantID != "default" || len(who.Groups) != 1 {
		t.Fatalf("whoami printed %q (%v)", out.String(), err)
	}
}
