package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
)

const skillsCfg = metaCfg + "meta:\n  fields:\n    - {name: task-uid, description: uid of the owning task}\nskills:\n  items:\n    - {name: extra, description: extra skill, content: \"extra body\"}\n"

func skillsRun(t *testing.T, cfg string, args ...string) (string, error) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(config.TenantEnv, "m")
	var out bytes.Buffer
	root := cli.NewRootCmd(cli.WithEngineOptions(engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) { return constEmbedder{}, nil })))
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append(args, "--config", cfgFile(t, cfg)))
	err := root.Execute()
	return out.String(), err
}

func TestSkillsInstallWritesRenderedSkillFiles(t *testing.T) {
	dir := t.TempDir()
	if out, err := skillsRun(t, skillsCfg, "skills", "install", "--dir", dir); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "any-rag", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.HasPrefix(s, "---\nname: any-rag\ndescription: ") || !strings.Contains(s, "task-uid") || !strings.Contains(s, "uid of the owning task") {
		t.Errorf("SKILL.md = %q", s)
	}
	if _, err := os.Stat(filepath.Join(dir, "extra", "SKILL.md")); err != nil {
		t.Errorf("extra skill not installed: %v", err)
	}
}

func TestSkillsInstallNamedAndShow(t *testing.T) {
	dir := t.TempDir()
	if out, err := skillsRun(t, skillsCfg, "skills", "install", "extra", "--dir", dir); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "any-rag")); err == nil {
		t.Error("unnamed skill installed")
	}
	out, err := skillsRun(t, skillsCfg, "skills", "show", "extra")
	if err != nil || !strings.Contains(out, "name: extra") || !strings.Contains(out, "extra body") {
		t.Errorf("show = %q, %v", out, err)
	}
	if _, err := skillsRun(t, skillsCfg, "skills", "show", "nope"); err == nil {
		t.Error("unknown skill accepted")
	}
}

func TestSkillsDisabledAreNotInstalled(t *testing.T) {
	dir := t.TempDir()
	cfg := skillsCfg + "    - {name: any-rag, enabled: false}\n"
	if out, err := skillsRun(t, cfg, "skills", "install", "--dir", dir); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "any-rag")); err == nil {
		t.Error("disabled skill installed")
	}
}
