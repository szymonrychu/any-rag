package config

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/structs"
	"github.com/knadh/koanf/v2"
	"gopkg.in/yaml.v3"
)

const (
	envPrefix = "ANY_RAG_"
	envPath   = "ANY_RAG_CONFIG"
	// envSessionKey is a documented non-key variable read as a ${VAR} source.
	envSessionKey = "ANY_RAG_UI_SESSION_KEY"
	fileName      = "any-rag.yaml"
)

// Options controls Load.
type Options struct {
	// Path is the explicit config file (--config); empty means search.
	Path string
	// Flags holds the command-line overrides keyed by flag name, see FlagKeys.
	Flags map[string]string
}

// FlagKeys maps override flag names to config key paths.
var FlagKeys = map[string]string{
	"log-level":    "log.level",
	"log-format":   "log.format",
	"database-url": "database.url",
}

// Load merges defaults, YAML file, ENV and flags (later wins), decodes strictly and
// validates. It also returns the sorted names of ANY_RAG_* ENV variables that were
// ignored because they are not config keys (never their values); the caller reports them.
func Load(opts Options) (*Config, []string, error) {
	k := koanf.New(".")
	if err := k.Load(structs.Provider(Default(), "koanf"), nil); err != nil {
		return nil, nil, err
	}
	sources, err := loadFile(k, opts.Path)
	if err != nil {
		return nil, nil, err
	}
	env, ignored := envOverrides(os.Environ(), sources)
	if err := k.Load(confmap.Provider(env, "."), nil); err != nil {
		return nil, nil, err
	}
	flags := map[string]any{}
	for name, v := range opts.Flags {
		if key, ok := FlagKeys[name]; ok {
			flags[key] = v
		}
	}
	if err := k.Load(confmap.Provider(flags, "."), nil); err != nil {
		return nil, nil, err
	}

	var cfg Config
	err = k.UnmarshalWithConf("", &cfg, koanf.UnmarshalConf{
		Tag: "koanf",
		DecoderConfig: &mapstructure.DecoderConfig{
			Result:      &cfg,
			TagName:     "koanf",
			ErrorUnused: true,
			DecodeHook: mapstructure.ComposeDecodeHookFunc(
				mapstructure.StringToTimeDurationHookFunc(),
				mapstructure.StringToSliceHookFunc(","),
				strictScalars,
			),
		},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("decode config: %w", fullKeyPaths(err))
	}
	if err := cfg.Validate(); err != nil {
		return nil, nil, err
	}
	return &cfg, ignored, nil
}

// loadFile merges the config file and returns the variable names its ${VAR} references use.
func loadFile(k *koanf.Koanf, explicit string) (map[string]bool, error) {
	path, required := explicit, explicit != ""
	if path == "" {
		path = os.Getenv(envPath)
		required = path != ""
	}
	if path == "" {
		path = findFile()
	}
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !required && errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read config: %w", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	sources := map[string]bool{}
	for _, m := range varRe.FindAllSubmatch(raw, -1) {
		sources[string(m[1])] = true
	}
	expandAll(doc)
	return sources, k.Load(confmap.Provider(doc, "."), nil)
}

// findFile returns ./any-rag.yaml, else the one in the user config dir, else "".
func findFile() string {
	candidates := []string{fileName}
	if dir, err := os.UserConfigDir(); err == nil {
		candidates = append(candidates, filepath.Join(dir, "any-rag", fileName))
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// envOverrides turns ANY_RAG_A__B=v into a.b=v. Only names with a "__" nesting
// separator are config keys. Other ANY_RAG_* names are not keys when they are
// ANY_RAG_CONFIG, ANY_RAG_UI_SESSION_KEY or a ${VAR} source in the config file;
// the rest are returned as ignored (sorted), so typos can be reported.
func envOverrides(environ []string, sources map[string]bool) (map[string]any, []string) {
	out := map[string]any{}
	var ignored []string
	for _, kv := range environ {
		name, val, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(name, envPrefix) {
			continue
		}
		if !strings.Contains(name, "__") {
			if name != envPath && name != envSessionKey && !sources[name] {
				ignored = append(ignored, name)
			}
			continue
		}
		key := strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(name, envPrefix)), "__", ".")
		out[key] = val
	}
	slices.Sort(ignored)
	return out, ignored
}

// strictScalars lets ENV strings decode into ints and bools, and rejects numbers
// with a fractional part for int fields; nothing else is coerced.
func strictScalars(_, to reflect.Type, data any) (any, error) {
	switch to.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		switch v := data.(type) {
		case string:
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%q is not an integer", v)
			}
			return n, nil
		case float32, float64:
			f := reflect.ValueOf(v).Float()
			if f != math.Trunc(f) {
				return nil, fmt.Errorf("%v is not an integer", v)
			}
		}
	case reflect.Bool:
		if v, ok := data.(string); ok {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return nil, fmt.Errorf("%q is not a boolean", v)
			}
			return b, nil
		}
	}
	return data, nil
}

// varOpen is the length of the "${" that opens a variable reference.
const varOpen = len("${")

var varRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// expand replaces ${VAR} and ${VAR:-default}; the default applies when VAR is unset or empty.
func expand(s string) string {
	return varRe.ReplaceAllStringFunc(s, func(m string) string {
		name, def, _ := strings.Cut(m[varOpen:len(m)-1], ":-")
		if v := os.Getenv(name); v != "" {
			return v
		}
		return def
	})
}

// expandAll expands strings in place inside maps and slices; it returns the
// expanded value, which differs from v only when v is a string.
func expandAll(v any) any {
	switch t := v.(type) {
	case string:
		return expand(t)
	case map[string]any:
		for k, e := range t {
			t[k] = expandAll(e)
		}
	case []any:
		for i, e := range t {
			t[i] = expandAll(e)
		}
	}
	return v
}

// mapKeyRe matches mapstructure's "[name]" map-key notation; "[0]" list indexes stay (names start with a non-digit).
var mapKeyRe = regexp.MustCompile(`\[(\D[^\]]*)\]`)

var invalidKeysRe = regexp.MustCompile(`'([^']*)' has invalid keys: ([^\n]+)`)

// fullKeyPaths rewrites mapstructure's "'queue' has invalid keys: wrokers" to name
// the full key path ("unknown key queue.wrokers"); other errors pass through.
func fullKeyPaths(err error) error {
	msg := err.Error()
	if !invalidKeysRe.MatchString(msg) {
		return err
	}
	var paths []string
	for _, m := range invalidKeysRe.FindAllStringSubmatch(msg, -1) {
		for _, key := range strings.Split(m[2], ", ") {
			paths = append(paths, strings.TrimPrefix(mapKeyRe.ReplaceAllString(m[1], ".$1")+"."+key, "."))
		}
	}
	return fmt.Errorf("unknown config key(s): %s", strings.Join(paths, ", "))
}
