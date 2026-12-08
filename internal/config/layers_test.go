package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/config"
)

func put(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// isolate points the user config at an empty dir and clears the config env.
func isolate(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
	t.Setenv("ANY_RAG_CONFIG", "")
	t.Setenv("ANY_RAG_DIR", "")
	return root
}

func loadOK(t *testing.T, opts config.Options) *config.Config {
	t.Helper()
	cfg, _, err := config.Load(opts)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return cfg
}

func TestLoadLayerPrecedence(t *testing.T) {
	root := isolate(t)
	home := filepath.Join(root, "home")
	project := filepath.Join(home, "parent", "project")
	extra := filepath.Join(root, "extra")
	explicit := filepath.Join(root, "explicit.yaml")
	tests := []struct {
		name  string
		files map[string]string
		dir   bool
		path  bool
		want  string
	}{
		{"user file loses to home dir", map[string]string{
			filepath.Join(root, "xdg", "any-rag", "any-rag.yaml"): "log: {level: error}\n",
			filepath.Join(home, ".any-rag", "config.yaml"):        "log: {level: warn}\n",
		}, false, false, "warn"},
		{"project dir beats parent and home", map[string]string{
			filepath.Join(home, ".any-rag", "config.yaml"):           "log: {level: warn}\n",
			filepath.Join(home, "parent", ".any-rag", "config.yaml"): "log: {level: error}\n",
			filepath.Join(project, ".any-rag", "config.yaml"):        "log: {level: info}\n",
		}, false, false, "info"},
		{"ANY_RAG_DIR beats project dir", map[string]string{
			filepath.Join(project, ".any-rag", "config.yaml"): "log: {level: info}\n",
			filepath.Join(extra, "config.yaml"):               "log: {level: warn}\n",
		}, true, false, "warn"},
		{"explicit file beats ANY_RAG_DIR", map[string]string{
			filepath.Join(extra, "config.yaml"): "log: {level: warn}\n",
			explicit:                            "log: {level: debug}\n",
		}, true, true, "debug"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for p, body := range tt.files {
				put(t, p, body)
				t.Cleanup(func() { _ = os.Remove(p) })
			}
			if tt.dir {
				t.Setenv("ANY_RAG_DIR", extra)
			}
			opts := config.Options{Dir: project, Home: home}
			if tt.path {
				opts.Path = explicit
			}
			if got := loadOK(t, opts).Log.Level; got != tt.want {
				t.Errorf("log.level = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLoadDirReadsDotConfigFilesAlphabetically(t *testing.T) {
	root := isolate(t)
	dir := filepath.Join(root, ".any-rag")
	put(t, filepath.Join(dir, "config.yaml"), "queue: {workers: 3}\n")
	put(t, filepath.Join(dir, "z.config.yaml"), "queue: {workers: 5}\n")
	put(t, filepath.Join(dir, "a.config.yaml"), "queue: {workers: 4}\n")
	if got := loadOK(t, config.Options{Dir: root, Home: root}).Queue.Workers; got != 5 {
		t.Errorf("workers = %d, want 5 (config.yaml, then a, then z)", got)
	}
}

func TestLoadNamedListMergesByNameAppendsAndDropsDisabled(t *testing.T) {
	root := isolate(t)
	put(t, filepath.Join(root, ".any-rag", "config.yaml"), `
embedders: {m: {kind: openai, model: m, dimensions: 2}}
collections:
  - {name: a, embedder: m}
  - {name: b, embedder: m, fts_language: simple}
`)
	put(t, filepath.Join(root, "work", ".any-rag", "config.yaml"), `
collections:
  - {name: a, enabled: false}
  - {name: b, fts_language: english}
  - {name: c, embedder: m}
`)
	cfg := loadOK(t, config.Options{Dir: filepath.Join(root, "work"), Home: root})
	var got []string
	for _, c := range cfg.Collections {
		got = append(got, c.Name+":"+c.Embedder+":"+c.FTSLanguage)
	}
	if want := "b:m:english c:m:"; strings.Join(got, " ") != want {
		t.Errorf("collections = %q, want %q", strings.Join(got, " "), want)
	}
}

func TestLoadNamedAccessRulesMergeDeeply(t *testing.T) {
	root := isolate(t)
	put(t, filepath.Join(root, ".any-rag", "config.yaml"), `
access:
  rules:
    - {name: docs, collection: "*", path: "docs/**", read: [users]}
`)
	put(t, filepath.Join(root, "work", ".any-rag", "config.yaml"), `
access:
  rules:
    - {name: docs, write: [editors]}
`)
	cfg := loadOK(t, config.Options{Dir: filepath.Join(root, "work"), Home: root})
	if len(cfg.Access.Rules) != 1 {
		t.Fatalf("rules = %+v, want one merged rule", cfg.Access.Rules)
	}
	r := cfg.Access.Rules[0]
	if r.Path != "docs/**" || strings.Join(r.Read, ",") != "users" || strings.Join(r.Write, ",") != "editors" {
		t.Errorf("rule = %+v, want path and read kept, write added", r)
	}
}

func TestLoadPlainListIsReplaced(t *testing.T) {
	root := isolate(t)
	put(t, filepath.Join(root, ".any-rag", "config.yaml"), "access: {admins: [x, y]}\n")
	put(t, filepath.Join(root, "work", ".any-rag", "config.yaml"), "access: {admins: [z]}\n")
	cfg := loadOK(t, config.Options{Dir: filepath.Join(root, "work"), Home: root})
	if got := strings.Join(cfg.Access.Admins, ","); got != "z" {
		t.Errorf("admins = %q, want z", got)
	}
}

func TestLoadVariableSourcesAreUnionedAcrossFiles(t *testing.T) {
	root := isolate(t)
	t.Setenv("ANY_RAG_LEVEL_VAR", "warn")
	put(t, filepath.Join(root, ".any-rag", "config.yaml"), "log: {level: \"${ANY_RAG_LEVEL_VAR}\"}\n")
	put(t, filepath.Join(root, "work", ".any-rag", "config.yaml"), "queue: {workers: 2}\n")
	cfg, ignored, err := config.Load(config.Options{Dir: filepath.Join(root, "work"), Home: root})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Log.Level != "warn" {
		t.Errorf("log.level = %q, want the variable expanded from the lower layer", cfg.Log.Level)
	}
	if len(ignored) != 0 {
		t.Errorf("a variable referenced in a lower layer is not an unknown ENV name: %v", ignored)
	}
}

func TestLoadDiscoveryOutsideHomeReadsOnlyStartDir(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
	t.Setenv("ANY_RAG_CONFIG", "")
	t.Setenv("ANY_RAG_DIR", "")
	put(t, filepath.Join(root, "work", ".any-rag", "config.yaml"), "queue: {workers: 7}\n")
	put(t, filepath.Join(root, ".any-rag", "config.yaml"), "queue: {workers: 9}\n")
	cfg, _, err := config.Load(config.Options{Dir: filepath.Join(root, "work"), Home: filepath.Join(root, "elsewhere")})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Queue.Workers != 7 {
		t.Errorf("only the start dir is read outside home: workers = %d", cfg.Queue.Workers)
	}
}

func TestLoadEmptyAnyRagDirWarnsAndContinues(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
	t.Setenv("ANY_RAG_CONFIG", "")
	t.Setenv("ANY_RAG_DIR", filepath.Join(root, "nothing"))
	var warned []string
	_, _, err := config.Load(config.Options{Dir: root, Home: root, Warn: func(m string) { warned = append(warned, m) }})
	if err != nil {
		t.Fatalf("an empty ANY_RAG_DIR must not fail: %v", err)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "ANY_RAG_DIR") {
		t.Errorf("want one ANY_RAG_DIR warning, got %v", warned)
	}
}

func TestLoadDecodeErrorNamesMergedFiles(t *testing.T) {
	root := isolate(t)
	put(t, filepath.Join(root, ".any-rag", "config.yaml"), "queue: {workers: 2}\n")
	put(t, filepath.Join(root, "bad.yaml"), "bogus: 1\n")
	_, _, err := config.Load(config.Options{Dir: root, Home: root, Path: filepath.Join(root, "bad.yaml")})
	if err == nil || !strings.Contains(err.Error(), "bad.yaml") || !strings.Contains(err.Error(), "bogus") {
		t.Errorf("error should name the merged files and the key: %v", err)
	}
}

func TestSkillsMergeByNameDisableAndResolveFiles(t *testing.T) {
	root := isolate(t)
	home := filepath.Join(root, "home")
	proj := filepath.Join(home, "p")
	put(t, filepath.Join(home, ".any-rag", "config.yaml"), "skills:\n  items:\n    - {name: a, description: da, content: ca}\n    - {name: b, description: db, content: cb}\n")
	put(t, filepath.Join(proj, ".any-rag", "config.yaml"), "skills:\n  instructions: false\n  items:\n    - {name: a, description: da2}\n    - {name: b, enabled: false}\n    - {name: any-rag, enabled: false}\n    - {name: c, description: dc, file: sub/c.md}\n")
	cfg := loadOK(t, config.Options{Dir: proj, Home: home})
	if cfg.Skills.Instructions {
		t.Error("instructions should be off")
	}
	if !reflect.DeepEqual(cfg.Skills.Disabled, []string{"b", "any-rag"}) {
		t.Errorf("disabled = %v", cfg.Skills.Disabled)
	}
	want := []config.SkillItem{
		{Name: "a", Description: "da2", Content: "ca"},
		{Name: "c", Description: "dc", File: filepath.Join(proj, ".any-rag", "sub", "c.md")},
	}
	if !reflect.DeepEqual(cfg.Skills.Items, want) {
		t.Errorf("items = %+v", cfg.Skills.Items)
	}
}

func TestSkillsInstructionsDefaultOn(t *testing.T) {
	isolate(t)
	if !loadOK(t, config.Options{Dir: t.TempDir(), Home: t.TempDir()}).Skills.Instructions {
		t.Error("instructions default is off")
	}
}

func TestSkillsValidation(t *testing.T) {
	root := isolate(t)
	for name, y := range map[string]string{
		"both content and file": "{name: a, description: d, content: c, file: f}",
		"neither":               "{name: a, description: d}",
		"no description":        "{name: a, content: c}",
		"bad name":              "{name: A_b, description: d, content: c}",
	} {
		p := put(t, filepath.Join(root, "bad.yaml"), "skills:\n  items:\n    - "+y+"\n")
		if _, _, err := config.Load(config.Options{Path: p, Dir: root, Home: root}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestSkillsBareBuiltinReEnablesAfterDisable(t *testing.T) {
	root := isolate(t)
	home := filepath.Join(root, "home")
	proj := filepath.Join(home, "p")
	put(t, filepath.Join(home, ".any-rag", "config.yaml"), "skills:\n  items:\n    - {name: any-rag, enabled: false}\n")
	put(t, filepath.Join(proj, ".any-rag", "config.yaml"), "skills:\n  items:\n    - {name: any-rag, enabled: true}\n")
	cfg := loadOK(t, config.Options{Dir: proj, Home: home})
	if len(cfg.Skills.Disabled) != 0 {
		t.Errorf("disabled = %v", cfg.Skills.Disabled)
	}
}
