package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
)

const metaCfg = "embedders:\n  e: {kind: local, model: m}\nlocal:\n  principal: {subject: root, groups: [eng]}\naccess:\n  admins: [eng]\n  rules:\n    - {collection: \"*\", path: \"**\", read: [eng], write: [eng]}\n"

func metaRun(t *testing.T, home string, args ...string) (string, error) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(config.TenantEnv, "m")
	var out bytes.Buffer
	root := cli.NewRootCmd(cli.WithEngineOptions(engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) { return constEmbedder{}, nil })))
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append(args, "--config", cfgFile(t, metaCfg)))
	err := root.Execute()
	return out.String(), err
}

func TestMetaCommandsRoundTrip(t *testing.T) {
	home := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out, err := metaRun(t, home, args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return out
	}
	run("collections", "create", "docs", "--embedder", "e")
	f := filepath.Join(t.TempDir(), "a.md")
	if err := os.WriteFile(f, []byte("# A\n\nalpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("ingest", f, "--collection", "docs", "--meta", "topic=x y", "--internal-meta", "task-uid=u1")

	type doc struct {
		Path         string            `json:"path"`
		Meta         map[string]string `json:"meta"`
		InternalMeta map[string]string `json:"internal_meta"`
	}
	get := func() doc {
		var d doc
		if err := json.Unmarshal([]byte(run("get", "docs/a.md", "-o", "json")), &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := get(); d.Meta["topic"] != "x y" || d.InternalMeta["task-uid"] != "u1" {
		t.Fatalf("after ingest: %+v", d)
	}
	if out := run("get", "docs/a.md"); !strings.Contains(out, "meta: topic=x y") || !strings.Contains(out, "internal_meta: task-uid=u1") {
		t.Fatalf("text get shows no meta lines:\n%s", out)
	}

	run("meta", "set", "docs/a.md", "k=v", "topic=z")
	run("meta", "set", "docs/a.md", "uid=7", "--internal")
	run("meta", "unset", "docs/a.md", "k")
	if d := get(); d.Meta["topic"] != "z" || d.Meta["k"] != "" || d.InternalMeta["uid"] != "7" || d.InternalMeta["task-uid"] != "u1" {
		t.Fatalf("after set/unset: %+v", d)
	}

	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{"topic"}, 1},
		{[]string{"topic", "z"}, 1},
		{[]string{"topic", "nope"}, 0},
		{[]string{"task-uid", "--internal"}, 1},
		{[]string{"task-uid"}, 0},
	} {
		var pg struct {
			Documents []doc `json:"documents"`
		}
		if err := json.Unmarshal([]byte(run(append([]string{"meta", "find"}, append(tc.args, "-o", "json")...)...)), &pg); err != nil || len(pg.Documents) != tc.want {
			t.Errorf("meta find %v = %+v, %v; want %d documents", tc.args, pg, err, tc.want)
		}
	}
	if out := run("meta", "find", "topic"); !strings.Contains(out, "docs/a.md") {
		t.Errorf("text find = %q", out)
	}
}

func TestMetaSetRejectsMalformedPairsAsUsage(t *testing.T) {
	for _, args := range [][]string{
		{"meta", "set", "docs/a.md", "novalue"},
		{"meta", "set", "nopath", "k=v"},
		{"meta", "set", "docs/a.md"},
	} {
		if _, err := metaRun(t, t.TempDir(), args...); cli.ExitCode(err) != cli.ExitUsage {
			t.Errorf("%v: err = %v, want usage error", args, err)
		}
	}
}

const fieldsCfg = metaCfg + "meta:\n  fields:\n    - {name: task-uid, description: owning task, pattern: 'T-[0-9]+', required: true}\n"

func fieldsRun(t *testing.T, home string, args ...string) string {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(config.TenantEnv, "m")
	var out bytes.Buffer
	root := cli.NewRootCmd(cli.WithEngineOptions(engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) { return constEmbedder{}, nil })))
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append(args, "--config", cfgFile(t, fieldsCfg)))
	if err := root.Execute(); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

func TestIngestWarnsAboutMissingRequiredInternalMeta(t *testing.T) {
	home := t.TempDir()
	fieldsRun(t, home, "collections", "create", "docs", "--embedder", "e")
	f := filepath.Join(t.TempDir(), "a.md")
	if err := os.WriteFile(f, []byte("# A\n\nalpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := fieldsRun(t, home, "ingest", f, "--collection", "docs"); !strings.Contains(out, "warning:") || !strings.Contains(out, "task-uid") {
		t.Fatalf("ingest output lacks the missing-field warning:\n%s", out)
	}
}

func TestMetaFieldsCommandListsTheDefinitions(t *testing.T) {
	if out := fieldsRun(t, t.TempDir(), "meta", "fields"); !strings.Contains(out, "task-uid (required; pattern T-[0-9]+): owning task") {
		t.Fatalf("meta fields = %q", out)
	}
}
