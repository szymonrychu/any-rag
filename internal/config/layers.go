package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// DirEnv names the variable that points at one extra .any-rag directory; it is not a config key.
	DirEnv = "ANY_RAG_DIR"
	// dirName is the per-directory config folder discovered from $HOME down to the working directory.
	dirName = ".any-rag"
	// mainFile is the file of a .any-rag directory read before its *.config.yaml files.
	mainFile = "config.yaml"
)

// layer is one parsed config file.
type layer struct {
	path string
	doc  map[string]any
}

// discover lists the config files that exist, lowest precedence first: the
// user-level file, then every .any-rag directory from $HOME down to the start
// directory (only the start directory when it is outside $HOME), then
// ANY_RAG_DIR. Each directory reads config.yaml and then *.config.yaml in
// alphabetical order. An empty or unreadable ANY_RAG_DIR is reported through warn.
func discover(opts Options, warn func(string)) []string {
	var files []string
	if dir, err := UserDir(); err == nil {
		files = appendIfFile(files, filepath.Join(dir, "any-rag", fileName))
	}
	for _, d := range walkDirs(opts) {
		files = append(files, dirFiles(filepath.Join(d, dirName))...)
	}
	if d := os.Getenv(DirEnv); d != "" {
		found := dirFiles(d)
		if len(found) == 0 {
			warn(fmt.Sprintf("%s=%s: no %s or *.config.yaml found, continuing without it", DirEnv, d, mainFile))
		}
		files = append(files, found...)
	}
	return files
}

// walkDirs is the start directory and its parents up to $HOME, outermost first;
// just the start directory when it is not inside $HOME.
func walkDirs(opts Options) []string {
	start := opts.Dir
	if start == "" {
		start, _ = os.Getwd()
	}
	home := opts.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	start, err := filepath.Abs(start)
	if err != nil {
		return nil
	}
	if home == "" {
		return []string{start}
	}
	home = filepath.Clean(home)
	rel, err := filepath.Rel(home, start)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return []string{start}
	}
	dirs := []string{home}
	if rel != "." {
		cur := home
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			cur = filepath.Join(cur, part)
			dirs = append(dirs, cur)
		}
	}
	return dirs
}

// dirFiles is config.yaml then the sorted *.config.yaml files of a directory.
func dirFiles(dir string) []string {
	files := appendIfFile(nil, filepath.Join(dir, mainFile))
	extra, _ := filepath.Glob(filepath.Join(dir, "*.config.yaml"))
	for _, p := range extra {
		files = appendIfFile(files, p)
	}
	return files
}

func appendIfFile(files []string, path string) []string {
	if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
		return append(files, path)
	}
	return files
}

// readLayer parses one file and records the variable names its ${VAR} references use.
func readLayer(path string, sources map[string]bool) (layer, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return layer{}, fmt.Errorf("read config: %w", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return layer{}, fmt.Errorf("parse %s: %w", path, err)
	}
	for _, m := range varRe.FindAllSubmatch(raw, -1) {
		sources[string(m[1])] = true
	}
	if doc == nil {
		doc = map[string]any{}
	}
	expandAll(doc)
	return layer{path: path, doc: doc}, nil
}

// readLayers reads the discovered files and then the explicit one (--config,
// else ANY_RAG_CONFIG), which is required to exist and has the top precedence.
func readLayers(opts Options, warn func(string)) ([]layer, map[string]bool, error) {
	paths := discover(opts, warn)
	explicit := opts.Path
	if explicit == "" {
		explicit = os.Getenv(envPath)
	}
	if explicit != "" {
		paths = append(paths, explicit)
	}
	sources := map[string]bool{}
	var layers []layer
	for _, p := range paths {
		l, err := readLayer(p, sources)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && p != explicit {
				continue
			}
			return nil, nil, err
		}
		layers = append(layers, l)
	}
	return layers, sources, nil
}

// mergeLayers deep-merges the layers, later over earlier, into one document.
// Maps merge key by key. Two lists of maps that all carry a string name merge by
// name: a matched item is deep-merged, a new one appended. Any other list is
// replaced. An item with enabled: false is dropped and the enabled key never
// reaches the decoder.
func mergeLayers(layers []layer) map[string]any {
	out := map[string]any{}
	for _, l := range layers {
		mergeMap(out, l.doc)
	}
	merged, _ := finalize(out).(map[string]any)
	return merged
}

func mergeMap(dst, src map[string]any) {
	for k, sv := range src {
		dst[k] = mergeValue(dst[k], sv)
	}
}

func mergeValue(dv, sv any) any {
	switch s := sv.(type) {
	case map[string]any:
		if d, ok := dv.(map[string]any); ok {
			mergeMap(d, s)
			return d
		}
		d := map[string]any{}
		mergeMap(d, s)
		return d
	case []any:
		if d, ok := dv.([]any); ok && named(d) && named(s) {
			return mergeNamed(d, s)
		}
		return s
	}
	return sv
}

// named reports whether l is a non-empty list whose items are all maps with a string name.
func named(l []any) bool {
	if len(l) == 0 {
		return false
	}
	for _, e := range l {
		if _, ok := itemName(e); !ok {
			return false
		}
	}
	return true
}

func itemName(e any) (string, bool) {
	m, ok := e.(map[string]any)
	if !ok {
		return "", false
	}
	n, ok := m["name"].(string)
	return n, ok
}

func mergeNamed(dst, src []any) []any {
	out := append([]any(nil), dst...)
	for _, e := range src {
		name, _ := itemName(e)
		matched := false
		for i, d := range out {
			if dn, _ := itemName(d); dn == name {
				out[i] = mergeValue(d, e)
				matched = true
				break
			}
		}
		if !matched {
			out = append(out, mergeValue(nil, e))
		}
	}
	return out
}

// finalize drops items with enabled: false from named lists and removes the
// enabled key from the rest, at any depth.
func finalize(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			t[k] = finalize(e)
		}
	case []any:
		if named(t) {
			kept := t[:0:0]
			for _, e := range t {
				m := e.(map[string]any)
				on, has := m["enabled"].(bool)
				delete(m, "enabled")
				if has && !on {
					continue
				}
				kept = append(kept, finalize(m))
			}
			return kept
		}
		for i, e := range t {
			t[i] = finalize(e)
		}
	}
	return v
}
