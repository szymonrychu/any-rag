package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const repoRoot = "../.."

func generated(t *testing.T) string {
	t.Helper()
	out := t.TempDir()
	if err := generate(repoRoot, out); err != nil {
		t.Fatalf("generate: %v", err)
	}
	return out
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestConfigReferenceShowsEnvTypeDefaultAndDescription(t *testing.T) {
	md := readFile(t, filepath.Join(generated(t), "config.md"))
	rows := map[string][]string{}
	for _, line := range strings.Split(md, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "| "), " | ")
		if len(cells) != 5 {
			t.Fatalf("row has %d cells, want 5: %s", len(cells), line)
		}
		for i, c := range cells {
			if strings.TrimSpace(c) == "" && i != 3 {
				t.Errorf("empty cell %d in row: %s", i, line)
			}
		}
		rows[strings.Trim(cells[0], "`")] = cells
	}
	cases := []struct{ key, env, typ, def string }{
		{"log.level", "ANY_RAG_LOG__LEVEL", "string", "`info`"},
		{"queue.lease", "ANY_RAG_QUEUE__LEASE", "duration", "`1m0s`"},
		{"queue.workers", "ANY_RAG_QUEUE__WORKERS", "int", "`2`"},
		{"tenancy.require_claim", "ANY_RAG_TENANCY__REQUIRE_CLAIM", "bool", "`false`"},
		{"server.roles", "ANY_RAG_SERVER__ROLES", "list of string", "`api,mcp,ui,worker`"},
		{"embedders.<name>.api_key", "ANY_RAG_EMBEDDERS__<NAME>__API_KEY", "string", ""},
		{"collections[].name", "YAML only", "string", ""},
	}
	for _, tc := range cases {
		row, ok := rows[tc.key]
		if !ok {
			t.Errorf("no row for %s", tc.key)
			continue
		}
		if strings.Trim(row[1], "`") != tc.env || row[2] != tc.typ || row[3] != tc.def {
			t.Errorf("%s: got env %q type %q default %q", tc.key, row[1], row[2], row[3])
		}
	}
}

func TestConfigReferenceNamesRedactedFields(t *testing.T) {
	md := readFile(t, filepath.Join(generated(t), "config.md"))
	for _, key := range []string{"database.url", "remote.url", "embedders.<name>.base_url", "embedders.<name>.api_key", "embedders.<name>.extra_body", "ui.session_key"} {
		if !strings.Contains(md, "`"+key+"`") {
			t.Errorf("redaction section does not name %s", key)
		}
	}
}

func TestCommittedReferencesAreFresh(t *testing.T) {
	out := generated(t)
	err := filepath.WalkDir(out, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(out, p)
		want := readFile(t, p)
		got, rerr := os.ReadFile(filepath.Join(repoRoot, "docs", "reference", rel))
		// A Windows checkout may convert line endings; content is what counts.
		if rerr != nil || lf(string(got)) != lf(want) {
			t.Errorf("docs/reference/%s is stale; run mise run docs:gen", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func lf(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

func TestConfigSchemaHasNoRequiredKeysAndDescribesDurationsEnumsAndDefaults(t *testing.T) {
	var schema struct {
		Defs map[string]struct {
			Required   []string                  `json:"required"`
			Properties map[string]map[string]any `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(generated(t), "config.schema.json"))), &schema); err != nil {
		t.Fatal(err)
	}
	for name, d := range schema.Defs {
		if len(d.Required) != 0 {
			t.Errorf("%s requires %v; partial YAML is valid", name, d.Required)
		}
	}
	lease := schema.Defs["Queue"].Properties["lease"]
	if _, ok := lease["oneOf"]; !ok || lease["default"] != "1m0s" {
		t.Errorf("queue.lease schema = %v, want a duration oneOf with default 1m0s", lease)
	}
	driver := schema.Defs["Database"].Properties["driver"]
	if enum, _ := driver["enum"].([]any); len(enum) != 2 || driver["default"] != "sqlite" {
		t.Errorf("database.driver schema = %v", driver)
	}
	if _, ok := schema.Defs["Embedder"].Properties["kind"]["enum"]; !ok {
		t.Error("embedders.kind has no enum")
	}
}
