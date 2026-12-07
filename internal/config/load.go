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

	"github.com/szymonrychu/any-rag/internal/rag"
)

const (
	envPrefix = "ANY_RAG_"
	envPath   = "ANY_RAG_CONFIG"
	// envSessionKey is a documented non-key variable read as a ${VAR} source.
	envSessionKey = "ANY_RAG_UI_SESSION_KEY"
	// TenantEnv names the variable that sets the local tenant; it is not a config key.
	TenantEnv = "ANY_RAG_TENANT"
	fileName  = "any-rag.yaml"
)

// Options controls Load.
type Options struct {
	// Path is the explicit config file (--config); empty means search.
	Path string
	// Flags holds the command-line overrides keyed by flag name, see FlagKeys.
	Flags map[string]string
	// Tenant is the local tenant (see ResolveTenant); empty keeps the user-level default.
	Tenant string
}

// ResolveTenant is the local tenant: ANY_RAG_TENANT wins over the --tenant
// flag value, deliberately, so a shell or CI environment pins the tenant of
// every command whatever flags a wrapper script passes.
func ResolveTenant(flag string) string {
	if v := os.Getenv(TenantEnv); v != "" {
		return v
	}
	return flag
}

// TenantDatabasePath is the SQLite file of a local tenant: <data_dir>/tenants/<tenant>.db.
func TenantDatabasePath(tenant string) string {
	return filepath.Join(dataDir(), "tenants", tenant+".db")
}

// applyTenant makes tenant the identity of the local principal and, with the
// sqlite driver, moves the store to the tenant's own file. Everything else
// stays as configured.
func (c *Config) applyTenant(tenant string) error {
	if tenant == "" {
		return nil
	}
	if !rag.TenantID(tenant).Valid() {
		return fmt.Errorf("tenant %q: must match [a-z0-9_-]{1,64}: %w", tenant, ErrInvalid)
	}
	c.Tenancy.DefaultTenant = tenant
	if c.Database.Driver == "sqlite" {
		c.Database.URL = "file:" + TenantDatabasePath(tenant)
	}
	return nil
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
	defaults, err := structs.Provider(Default(), "koanf").Read()
	if err != nil {
		return nil, nil, err
	}
	expandAll(defaults)
	if err := k.Load(confmap.Provider(defaults, "."), nil); err != nil {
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
	var md mapstructure.Metadata
	err = k.UnmarshalWithConf("", &cfg, koanf.UnmarshalConf{
		Tag: "koanf",
		DecoderConfig: &mapstructure.DecoderConfig{
			Result:   &cfg,
			TagName:  "koanf",
			Metadata: &md,
			DecodeHook: mapstructure.ComposeDecodeHookFunc(
				mapstructure.StringToTimeDurationHookFunc(),
				mapstructure.StringToSliceHookFunc(","),
				strictScalars,
			),
		},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("decode config: %w", err)
	}
	if len(md.Unused) > 0 {
		unused := slices.Sorted(slices.Values(md.Unused))
		return nil, nil, fmt.Errorf("decode config: unknown config key(s): %s", strings.Join(unused, ", "))
	}
	if err := cfg.applyTenant(opts.Tenant); err != nil {
		return nil, nil, err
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

// UserDir is the per-user config directory on every OS: an absolute
// XDG_CONFIG_HOME when set (os.UserConfigDir honours it on Linux only), else
// os.UserConfigDir. The config file and the login token cache both live under it.
func UserDir() (string, error) {
	if d := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(d) {
		return d, nil
	}
	return os.UserConfigDir()
}

// findFile returns ./any-rag.yaml, else the one in the user config dir, else "".
func findFile() string {
	candidates := []string{fileName}
	if dir, err := UserDir(); err == nil {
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
			if name != envPath && name != envSessionKey && name != TenantEnv && !sources[name] {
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
				return nil, errors.New("not an integer")
			}
			return n, nil
		case float32, float64:
			f := reflect.ValueOf(v).Float()
			if f != math.Trunc(f) {
				return nil, errors.New("not an integer")
			}
		}
	case reflect.Bool:
		if v, ok := data.(string); ok {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return nil, errors.New("not a boolean")
			}
			return b, nil
		}
	}
	return data, nil
}

// varOpen opens a ${VAR} reference.
const varOpen = "${"

var varRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// expand replaces ${VAR} and ${VAR:-default}; the default applies when VAR is unset or empty.
func expand(s string) string {
	return varRe.ReplaceAllStringFunc(s, func(m string) string {
		name, def, _ := strings.Cut(m[len(varOpen):len(m)-1], ":-")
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
