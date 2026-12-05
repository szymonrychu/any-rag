package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
	fileName  = "any-rag.yaml"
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

// Load merges defaults, YAML file, ENV and flags (later wins), decodes strictly and validates.
func Load(opts Options) (*Config, error) {
	k := koanf.New(".")
	if err := k.Load(structs.Provider(Default(), "koanf"), nil); err != nil {
		return nil, err
	}
	if err := loadFile(k, opts.Path); err != nil {
		return nil, err
	}
	if err := k.Load(confmap.Provider(envOverrides(os.Environ()), "."), nil); err != nil {
		return nil, err
	}
	flags := map[string]any{}
	for name, v := range opts.Flags {
		if key, ok := FlagKeys[name]; ok {
			flags[key] = v
		}
	}
	if err := k.Load(confmap.Provider(flags, "."), nil); err != nil {
		return nil, err
	}

	var cfg Config
	err := k.UnmarshalWithConf("", &cfg, koanf.UnmarshalConf{
		Tag: "koanf",
		DecoderConfig: &mapstructure.DecoderConfig{
			Result:           &cfg,
			TagName:          "koanf",
			ErrorUnused:      true,
			WeaklyTypedInput: true,
			DecodeHook: mapstructure.ComposeDecodeHookFunc(
				mapstructure.StringToTimeDurationHookFunc(),
				mapstructure.StringToSliceHookFunc(","),
			),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func loadFile(k *koanf.Koanf, explicit string) error {
	path, required := explicit, explicit != ""
	if path == "" {
		path, required = os.Getenv(envPath), os.Getenv(envPath) != ""
	}
	if path == "" {
		path = findFile()
	}
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !required && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read config: %w", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	expandAll(doc)
	return k.Load(confmap.Provider(doc, "."), nil)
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
// separator are config keys, so ANY_RAG_CONFIG and ${ANY_RAG_X} sources are ignored.
func envOverrides(environ []string) map[string]any {
	out := map[string]any{}
	for _, kv := range environ {
		name, val, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(name, envPrefix) || !strings.Contains(name, "__") {
			continue
		}
		key := strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(name, envPrefix)), "__", ".")
		out[key] = val
	}
	return out
}

var varRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// expand replaces ${VAR} and ${VAR:-default}; the default applies when VAR is unset or empty.
func expand(s string) string {
	return varRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := varRe.FindStringSubmatch(m)
		if v := os.Getenv(sub[1]); v != "" {
			return v
		}
		return sub[2]
	})
}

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
