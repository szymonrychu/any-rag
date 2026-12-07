package cli_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
)

type whoamiOut struct {
	Subject  string `json:"subject"`
	TenantID string `json:"tenant_id"`
	Database string `json:"database"`
}

// tenantRun runs the CLI with HOME as the user data dir and ANY_RAG_TENANT as given.
func tenantRun(t *testing.T, home, env string, args ...string) (string, error) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(config.TenantEnv, env)
	var out bytes.Buffer
	root := cli.NewRootCmd(cli.WithEngineOptions(engine.WithLocalFactory(func(config.Embedder) (embed.Embedder, error) { return constEmbedder{}, nil })))
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append(args, "--config", cfgFile(t, "embedders:\n  e: {kind: local, model: m}\n")))
	err := root.Execute()
	return out.String(), err
}

func TestLocalTenantPrecedenceAndDatabaseFile(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".local", "share", "any-rag")
	for _, tc := range []struct {
		name, env string
		args      []string
		tenant    string
		db        string
	}{
		{"unset keeps the user-level file", "", nil, "default", filepath.Join(data, "any-rag.db")},
		{"flag", "", []string{"--tenant", "acme"}, "acme", filepath.Join(data, "tenants", "acme.db")},
		{"env", "globex", nil, "globex", filepath.Join(data, "tenants", "globex.db")},
		{"env wins over flag", "globex", []string{"--tenant", "acme"}, "globex", filepath.Join(data, "tenants", "globex.db")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := tenantRun(t, home, tc.env, append([]string{"whoami"}, tc.args...)...)
			var who whoamiOut
			if err != nil || json.Unmarshal([]byte(out), &who) != nil {
				t.Fatalf("whoami = %q, %v", out, err)
			}
			if who.TenantID != tc.tenant || who.Database != tc.db {
				t.Fatalf("whoami = %+v, want tenant %s and database %s", who, tc.tenant, tc.db)
			}
		})
	}
	st, err := os.Stat(filepath.Join(data, "tenants"))
	if err != nil {
		t.Fatalf("tenants dir: %v", err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o700 {
		t.Fatalf("tenants dir mode = %v; want 0700", st.Mode().Perm())
	}
}

func TestEachLocalTenantHasItsOwnStore(t *testing.T) {
	home := t.TempDir()
	if _, err := tenantRun(t, home, "a", "collections", "create", "only-a", "--embedder", "e"); err != nil {
		t.Fatal(err)
	}
	out, err := tenantRun(t, home, "a", "collections", "list", "-o", "json")
	if err != nil || !strings.Contains(out, "only-a") {
		t.Fatalf("tenant a lists %q, %v", out, err)
	}
	if out, err = tenantRun(t, home, "b", "collections", "list", "-o", "json"); err != nil || strings.Contains(out, "only-a") {
		t.Fatalf("tenant b lists %q, %v; want nothing of a", out, err)
	}
}

func TestInvalidLocalTenantIsAConfigError(t *testing.T) {
	for _, bad := range []string{"Acme", "a/b", "..", strings.Repeat("a", 65)} {
		_, err := tenantRun(t, t.TempDir(), "", "whoami", "--tenant", bad)
		if cli.ExitCode(err) != cli.ExitConfig {
			t.Errorf("tenant %q: err = %v, want exit %d", bad, err, cli.ExitConfig)
		}
	}
}

// In remote mode the set tenant is sent as the selection header on every
// request and nothing else of the local principal is.
func TestRemoteClientSendsTheTenantSelection(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("X-Any-Rag-Tenant"))
		_, _ = w.Write([]byte(`{"subject":"remote","tenant_id":"acme","groups":[],"admin":false}`))
	}))
	t.Cleanup(srv.Close)
	remote := "remote:\n  url: " + srv.URL + "\nlocal:\n  principal: {subject: root, groups: [g1]}\n"
	for _, tc := range []struct{ env, flag, want string }{{"", "", ""}, {"", "acme", "acme"}, {"globex", "acme", "globex"}} {
		got = nil
		t.Setenv("HOME", t.TempDir())
		t.Setenv(config.TenantEnv, tc.env)
		args := []string{"whoami", "--config", cfgFile(t, remote)}
		if tc.flag != "" {
			args = append(args, "--tenant", tc.flag)
		}
		if _, err := runCLI(t, args...); err != nil || len(got) != 1 || got[0] != tc.want {
			t.Fatalf("env %q flag %q: headers %q, err %v; want %q", tc.env, tc.flag, got, err, tc.want)
		}
	}
}
