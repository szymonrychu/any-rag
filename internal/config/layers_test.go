package config_test

import (
	"os"
	"path/filepath"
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

// layerTree builds user config, home, parent and project .any-rag dirs, an
// ANY_RAG_DIR and an explicit file, and returns the options that load them.
func layerTree(t *testing.T) (config.Options, string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	project := filepath.Join(home, "parent", "project")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
	t.Setenv("ANY_RAG_CONFIG", "")
	t.Setenv("ANY_RAG_DIR", "")
	put(t, filepath.Join(root, "xdg", "any-rag", "any-rag.yaml"), `
log: {level: error, format: text}
queue: {workers: 1}
embedders: {m: {kind: openai, model: m, dimensions: 2}}
`)
	put(t, filepath.Join(home, ".any-rag", "config.yaml"), `
log: {level: warn}
collections:
  - {name: a, embedder: m}
  - {name: b, embedder: m, fts_language: simple}
access:
  admins: [x, y]
  rules:
    - {name: open, collection: "*", path: "**", read: [users], write: [users]}
    - {name: docs, collection: "*", path: "docs/**", read: [users]}
`)
	put(t, filepath.Join(home, "parent", ".any-rag", "config.yaml"), `
queue: {workers: 2}
collections:
  - {name: b, fts_language: english}
  - {name: c, embedder: m}
access: {admins: [z]}
`)
	put(t, filepath.Join(project, ".any-rag", "config.yaml"), `
log: {level: info}
queue: {workers: 3}
`)
	put(t, filepath.Join(project, ".any-rag", "z.config.yaml"), "queue: {workers: 5}\n")
	put(t, filepath.Join(project, ".any-rag", "a.config.yaml"), "queue: {workers: 4}\n")
	extra := filepath.Join(root, "extra", ".any-rag")
	put(t, filepath.Join(extra, "config.yaml"), `
log: {format: json}
collections: [{name: a, enabled: false}]
access:
  rules:
    - {name: docs, write: [editors]}
    - {name: extra, collection: "*", path: "x/**", read: [users]}
`)
	t.Setenv("ANY_RAG_DIR", extra)
	explicit := put(t, filepath.Join(root, "explicit.yaml"), "log: {level: debug}\n")
	return config.Options{Dir: project, Home: home, Path: explicit}, root
}

func TestLoadLayeredDiscovery(t *testing.T) {
	opts, _ := layerTree(t)
	var files []string
	opts.OnFile = func(p string) { files = append(files, p) }
	cfg, _, err := config.Load(opts)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	names := func() (out []string) {
		for _, c := range cfg.Collections {
			out = append(out, c.Name+":"+c.FTSLanguage)
		}
		return out
	}()
	rules := func() (out []string) {
		for _, r := range cfg.Access.Rules {
			out = append(out, r.Name+":"+strings.Join(r.Read, ",")+"/"+strings.Join(r.Write, ","))
		}
		return out
	}()
	tests := []struct {
		name string
		got  any
		want any
	}{
		{"explicit file beats every layer", cfg.Log.Level, "debug"},
		{"ANY_RAG_DIR beats user file", cfg.Log.Format, "json"},
		{"later dotted file in a dir wins, alphabetical", cfg.Queue.Workers, 5},
		{"named list: merge by name, append new, enabled false removes", strings.Join(names, " "), "b:english c:"},
		{"named access rules merge deeply and append", strings.Join(rules, " "), "open:users/users docs:users/editors extra:users/"},
		{"plain list is replaced", strings.Join(cfg.Access.Admins, ","), "z"},
		{"file count", len(files), 8},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, tt.got, tt.want)
		}
	}
	if !strings.HasSuffix(files[len(files)-1], "explicit.yaml") {
		t.Errorf("explicit file must load last: %v", files)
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
	opts, root := layerTree(t)
	put(t, filepath.Join(root, "bad.yaml"), "bogus: 1\n")
	opts.Path = filepath.Join(root, "bad.yaml")
	_, _, err := config.Load(opts)
	if err == nil || !strings.Contains(err.Error(), "bad.yaml") || !strings.Contains(err.Error(), "bogus") {
		t.Errorf("error should name the merged files and the key: %v", err)
	}
}
