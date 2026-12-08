package skills_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/skills"
)

var fields = []rag.MetaField{{Name: "task-uid", Description: "uid of the owning task", Required: true}}

func body(t *testing.T, cfg config.Skills, name string) (string, bool) {
	t.Helper()
	ss, err := skills.Render(cfg, fields)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range ss {
		if s.Name == name {
			return s.Body, true
		}
	}
	return "", false
}

func TestRenderDefaultListsTheFieldDefinitions(t *testing.T) {
	b, ok := body(t, config.Skills{}, "any-rag")
	if !ok || !strings.Contains(b, "task-uid") || !strings.Contains(b, "uid of the owning task") {
		t.Fatalf("default skill missing or without the field: %q", b)
	}
}

func TestRenderOverrideDisableAndAdd(t *testing.T) {
	override := config.Skills{Items: []config.SkillItem{{Name: "any-rag", Description: "d", Content: "mine {{.FieldsText}}"}}}
	if b, _ := body(t, override, "any-rag"); !strings.HasPrefix(b, "mine - task-uid") || strings.Contains(b, "When") {
		t.Errorf("override body = %q", b)
	}
	if _, ok := body(t, config.Skills{Disabled: []string{"any-rag"}}, "any-rag"); ok {
		t.Error("disabled skill still rendered")
	}
	f := filepath.Join(t.TempDir(), "x.md")
	if err := os.WriteFile(f, []byte("from file {{len .Fields}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, ok := body(t, config.Skills{Items: []config.SkillItem{{Name: "extra", Description: "d", File: f}}}, "extra"); !ok || b != "from file 1\n" {
		t.Errorf("file skill = %q, %v", b, ok)
	}
}

func TestInstallOverwritesOnlyItsOwnFiles(t *testing.T) {
	dir := t.TempDir()
	ss, err := skills.Render(config.Skills{Items: []config.SkillItem{{Name: "other", Description: "d", Content: "v1"}}}, fields)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := skills.Install(dir, ss); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "other", "SKILL.md"))
	if err != nil || !strings.HasPrefix(string(raw), "---\nname: other\ndescription: d\n---\n") {
		t.Fatalf("frontmatter: %q %v", raw, err)
	}
	ss, _ = skills.Render(config.Skills{Items: []config.SkillItem{{Name: "other", Description: "d", Content: "v2"}}}, fields)
	if _, err := skills.Install(dir, ss); err != nil {
		t.Fatal(err)
	}
	if raw, _ = os.ReadFile(filepath.Join(dir, "other", "SKILL.md")); !strings.Contains(string(raw), "v2") {
		t.Errorf("own file not overwritten: %q", raw)
	}
	foreign := filepath.Join(dir, "any-rag", "SKILL.md")
	if err := os.WriteFile(foreign, []byte("hand written"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := skills.Install(dir, ss); err == nil {
		t.Error("overwriting a foreign file did not fail")
	}
	if raw, _ = os.ReadFile(foreign); string(raw) != "hand written" {
		t.Errorf("foreign file changed: %q", raw)
	}
}

func TestRenderBareBuiltinItemKeepsBuiltinBody(t *testing.T) {
	b, ok := body(t, config.Skills{Items: []config.SkillItem{{Name: "any-rag"}}}, "any-rag")
	if !ok || !strings.Contains(b, "task-uid") {
		t.Fatalf("bare built-in item lost the built-in body: %q", b)
	}
}
