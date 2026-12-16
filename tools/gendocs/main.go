// Command gendocs writes the generated references under docs/reference: the config
// JSON Schema, the config table and the CLI reference. Run it from the repo root.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	gopath "path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/invopop/jsonschema"
	"github.com/spf13/cobra/doc"
	"gopkg.in/yaml.v3"

	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/config"
)

const modulePath = "github.com/szymonrychu/any-rag"

func main() {
	if err := generate(".", filepath.Join("docs", "reference")); err != nil {
		fmt.Fprintln(os.Stderr, "gendocs:", err)
		os.Exit(1)
	}
}

// generate reads the config sources under root and rewrites outDir.
func generate(root, outDir string) error {
	comments, err := configComments(root)
	if err != nil {
		return err
	}
	r := &jsonschema.Reflector{
		FieldNameTag:               "koanf",
		CommentMap:                 comments,
		RequiredFromJSONSchemaTags: true, // strict decoding fills defaults, so no key is required
		Mapper:                     schemaMapper,
	}
	root0 := r.Reflect(&config.Config{})
	applyDefaultsAndEnums(root0, reflect.TypeOf(config.Config{}), reflect.ValueOf(config.Default()))
	schema, err := json.MarshalIndent(root0, "", "  ")
	if err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(outDir, "cli")); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(outDir, "cli"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "config.schema.json"), append(schema, '\n'), 0o644); err != nil {
		return err
	}
	md, err := renderConfig(comments)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "config.md"), []byte(md), 0o644); err != nil {
		return err
	}
	cmd := cli.NewRootCmd()
	cmd.DisableAutoGenTag = true
	return doc.GenMarkdownTree(cmd, filepath.Join(outDir, "cli"))
}

// configComments extracts the doc comments of internal/config keyed by the package
// import path. The extractor builds its keys from the OS path (backslashes on
// Windows, a relative root prefix elsewhere), so the keys are rewritten to the
// import path the reflector looks up.
func configComments(root string) (map[string]string, error) {
	dir := filepath.Join(root, "internal", "config")
	raw := map[string]string{}
	r := &jsonschema.Reflector{CommentMap: raw}
	if err := r.AddGoComments(modulePath, dir); err != nil {
		return nil, err
	}
	extractorPrefix := gopath.Join(modulePath, filepath.Dir(filepath.Join(dir, "x.go")))
	want := modulePath + "/internal/config"
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		if rest, ok := strings.CutPrefix(k, extractorPrefix); ok {
			k = want + rest
		}
		out[k] = v
	}
	return out, nil
}

var durationType = reflect.TypeOf(time.Duration(0))

// schemaMapper maps time.Duration to what the decoder accepts: a Go duration
// string or an integer count of nanoseconds.
func schemaMapper(t reflect.Type) *jsonschema.Schema {
	if t != durationType {
		return nil
	}
	return &jsonschema.Schema{OneOf: []*jsonschema.Schema{
		{Type: "string", Pattern: `^[+]?(([0-9]+(\.[0-9]*)?|\.[0-9]+)(ns|us|µs|μs|ms|s|m|h))+$`},
		{Type: "integer"},
	}}
}

// enums lists the closed value sets Validate enforces, by schema definition and key.
var enums = map[string][]any{
	"Database.driver": {"sqlite", "postgres"},
	"Server.roles":    {"api", "mcp", "ui", "worker"}, // the items of the list
	"Embedder.kind":   {"openai", "local"},
	"Log.level":       {"debug", "info", "warn", "error"},
	"Log.format":      {"text", "json"},
}

// applyDefaultsAndEnums sets the default of every non-zero scalar from config.Default
// and the enums on the definitions of struct type t.
func applyDefaultsAndEnums(root *jsonschema.Schema, t reflect.Type, v reflect.Value) {
	for i := range t.NumField() {
		f := t.Field(i)
		switch ft := f.Type; {
		case ft.Kind() == reflect.Struct && ft != durationType:
			applyDefaultsAndEnums(root, ft, v.Field(i))
		case ft.Kind() == reflect.Map && ft.Elem().Kind() == reflect.Struct,
			ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Struct:
			applyDefaultsAndEnums(root, ft.Elem(), reflect.Zero(ft.Elem()))
		}
	}
	def := root.Definitions[t.Name()]
	if def == nil {
		return
	}
	for i := range t.NumField() {
		f := t.Field(i)
		prop, ok := def.Properties.Get(f.Tag.Get("koanf"))
		if !ok {
			continue
		}
		if e, ok := enums[t.Name()+"."+f.Tag.Get("koanf")]; ok {
			if prop.Items != nil {
				prop.Items.Enum = e
			} else {
				prop.Enum = e
			}
		}
		if f.Type == durationType {
			prop.Description = withDurationNote(prop.Description)
		}
		fv := v.Field(i)
		if fv.IsZero() || f.Type.Kind() == reflect.Struct && f.Type != durationType || f.Type.Kind() == reflect.Map {
			continue
		}
		prop.Default = defaultValue(fv)
	}
}

// withDurationNote tells readers how a duration is written in ENV and YAML.
func withDurationNote(desc string) string {
	return desc + " ENV values need a unit (for example 60s); a YAML integer means nanoseconds."
}

func defaultValue(v reflect.Value) any {
	if v.Type() == durationType {
		return v.Interface().(time.Duration).String()
	}
	if v.Kind() == reflect.String {
		return portable(v.String())
	}
	return v.Interface()
}

// portable keeps generated text machine independent: the home directory becomes
// $HOME and path separators become slashes.
func portable(s string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		s = strings.ReplaceAll(s, home, "$HOME")
	}
	return strings.ReplaceAll(s, "\\", "/")
}

type row struct{ key, env, typ, def, desc string }

func renderConfig(comments map[string]string) (string, error) {
	var rows []row
	walk(reflect.TypeOf(config.Config{}), reflect.ValueOf(config.Default()), "", true, comments, &rows)
	var b bytes.Buffer
	b.WriteString("# Configuration reference\n\n")
	b.WriteString("Generated by `mise run docs:gen` from the `Config` struct; do not edit.\n\n")
	b.WriteString("Load order: defaults, merged YAML layers (lowest first: the user config dir file `any-rag/any-rag.yaml`; then, from `$HOME` down to the working directory (only the working directory when outside `$HOME`), each directory's `.any-rag/config.yaml` followed by its `.any-rag/*.config.yaml` alphabetically; then the `.any-rag` directory named by `ANY_RAG_DIR`, which only warns when it holds nothing; then `--config` or `ANY_RAG_CONFIG`), ")
	b.WriteString("ENV, flags. ENV names are `ANY_RAG_` plus the key path upper-cased with `__` between levels. ")
	b.WriteString("Layers deep-merge: maps key by key; lists of maps that all carry a string `name` (collections, access rules, tenants) merge by name, matched items deep-merged and new ones appended; every other list is replaced; `enabled: false` on a named item removes it. ")
	b.WriteString("List values from ENV are comma-separated. Keys under a map (`<name>`) or inside a list (`[]`) ")
	b.WriteString("cannot be set from ENV; use YAML. `${VAR}` and `${VAR:-default}` expand in YAML strings. ")
	b.WriteString("The local tenant identity comes from `ANY_RAG_TENANT` over `--tenant` over `tenancy.default_tenant`; ")
	b.WriteString("a set local tenant with the sqlite driver uses `<data_dir>/tenants/<tenant>.db`.\n\n")
	b.WriteString("| Key | ENV | Type | Default | Description |\n|---|---|---|---|---|\n")
	for _, r := range rows {
		env := "`" + r.env + "`"
		if r.env == yamlOnly {
			env = yamlOnly
		}
		def := ""
		if r.def != "" {
			def = "`" + r.def + "`"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s |\n", r.key, env, r.typ, def, r.desc)
	}
	b.WriteString("\n## Redaction in `config show`\n\n")
	b.WriteString("`config show` prints the effective configuration with these fields masked:\n\n")
	redactedFields, err := redactedFields()
	if err != nil {
		return "", err
	}
	for _, f := range redactedFields {
		fmt.Fprintf(&b, "- `%s`: %s\n", f.key, f.how)
	}
	b.WriteString("\nURLs keep only scheme and host (IPv6 zone and port included, verbatim); anything that is not ")
	b.WriteString("`scheme://host` is shown as `***`. Secrets embedded in a URL path are not detectable, ")
	b.WriteString("so pass them through `${VAR}` fields instead.\n")
	return b.String(), nil
}

const yamlOnly = "YAML only"

type redactedField struct{ key, how string }

const (
	probeLeaf  = "leaf"
	probePlain = "m"
	probeURL   = "https://example.com/p"
)

// redactedFields derives the masked fields from Config.Redacted: every string
// field (and map leaf) is set to a probe value and the fields that come back
// changed are the masked ones. A plain probe tells masked fields from unchanged
// ones, a URL probe tells URL rebuilding from full masking.
func redactedFields() ([]redactedField, error) {
	plain, err := probe(probePlain)
	if err != nil {
		return nil, err
	}
	urls, err := probe(probeURL)
	if err != nil {
		return nil, err
	}
	var keys []string
	for k, v := range plain {
		if v == "***" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var out []redactedField
	for _, k := range keys {
		how := "`***` when set"
		switch {
		case strings.HasPrefix(urls[k], "https://example.com") && urls[k] != probeURL:
			how = "URL rebuilt from scheme and host"
		case strings.HasSuffix(k, "."+probeLeaf):
			k = strings.TrimSuffix(k, "."+probeLeaf)
			how = "every leaf value `***`, keys kept"
		}
		out = append(out, redactedField{strings.ReplaceAll(k, ".x.", ".<name>."), how})
	}
	return out, nil
}

// probe returns the flattened redacted configuration of a Config whose every
// string is value.
func probe(value string) (map[string]string, error) {
	var c config.Config
	fillStrings(reflect.ValueOf(&c).Elem(), value)
	var tree map[string]any
	if err := yaml.Unmarshal([]byte(c.Redacted().String()), &tree); err != nil {
		return nil, err
	}
	flat := map[string]string{}
	flatten("", tree, flat)
	return flat, nil
}

func fillStrings(v reflect.Value, value string) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(value)
	case reflect.Struct:
		for i := range v.NumField() {
			fillStrings(v.Field(i), value)
		}
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		if v.Type().Elem().Kind() == reflect.Interface {
			m.SetMapIndex(reflect.ValueOf(probeLeaf), reflect.ValueOf(value))
		} else {
			e := reflect.New(v.Type().Elem()).Elem()
			fillStrings(e, value)
			m.SetMapIndex(reflect.ValueOf("x"), e)
		}
		v.Set(m)
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Struct {
			e := reflect.New(v.Type().Elem()).Elem()
			fillStrings(e, value)
			v.Set(reflect.Append(v, e))
		}
	}
}

func flatten(prefix string, node any, out map[string]string) {
	switch n := node.(type) {
	case map[string]any:
		for k, v := range n {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			flatten(p, v, out)
		}
	case []any:
		for _, v := range n {
			flatten(prefix+"[]", v, out)
		}
	case string:
		out[prefix] = n
	}
}

// walk appends one row per leaf key; structs recurse, maps and lists of structs
// recurse with a placeholder segment.
func walk(t reflect.Type, v reflect.Value, path string, envOK bool, comments map[string]string, rows *[]row) {
	for i := range t.NumField() {
		f := t.Field(i)
		name := f.Tag.Get("koanf")
		key := name
		if path != "" {
			key = path + "." + name
		}
		desc := comments[t.PkgPath()+"."+t.Name()+"."+f.Name]
		var fv reflect.Value
		if v.IsValid() {
			fv = v.Field(i)
		}
		ft := f.Type
		switch {
		case ft.Kind() == reflect.Struct:
			walk(ft, fv, key, envOK, comments, rows)
		case ft.Kind() == reflect.Map && ft.Elem().Kind() == reflect.Struct:
			walk(ft.Elem(), reflect.Value{}, key+".<name>", envOK, comments, rows)
		case ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Struct:
			walk(ft.Elem(), reflect.Value{}, key+"[]", false, comments, rows)
		default:
			typ, def := describe(ft, fv)
			if ft == durationType {
				desc = withDurationNote(desc)
			}
			*rows = append(*rows, row{key, envName(key, envOK), typ, def, desc})
		}
	}
}

func envName(key string, ok bool) string {
	if !ok || strings.Contains(key, "[]") {
		return yamlOnly
	}
	parts := strings.Split(key, ".")
	for i, p := range parts {
		parts[i] = strings.ToUpper(p)
	}
	return "ANY_RAG_" + strings.Join(parts, "__")
}

func describe(t reflect.Type, v reflect.Value) (typ, def string) {
	switch {
	case t == durationType:
		typ = "duration"
	case t.Kind() == reflect.Slice:
		typ = "list of " + t.Elem().Kind().String()
	case t.Kind() == reflect.Map:
		typ = "map"
	default:
		typ = t.Kind().String()
	}
	if !v.IsValid() {
		return typ, ""
	}
	if v.IsZero() {
		switch t.Kind() {
		case reflect.String, reflect.Slice, reflect.Map:
			return typ, ""
		}
	}
	if t.Kind() == reflect.Slice {
		var parts []string
		for i := range v.Len() {
			parts = append(parts, fmt.Sprint(v.Index(i).Interface()))
		}
		return typ, strings.Join(parts, ",")
	}
	return typ, portable(fmt.Sprint(v.Interface()))
}
