package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/cli"
)

// adminCfg is a config over its own SQLite file; groups is the local principal's groups.
func adminCfg(t *testing.T, embedURL, groups, extra string) string {
	t.Helper()
	db := filepath.ToSlash(filepath.Join(t.TempDir(), "a.db"))
	return cfgFile(t, fmt.Sprintf("database: {driver: sqlite, url: 'file:%s'}\n"+
		"embedders:\n  stub: {kind: openai, base_url: '%s', model: m, dimensions: 8}\n"+
		"local: {principal: {subject: op, groups: %s}}\n"+
		"access:\n  admins: [admins]\n  rules:\n    - {collection: '*', path: '**', read: [admins], write: [admins]}\n%s", db, embedURL, groups, extra))
}

func run(t *testing.T, cfg string, args ...string) (string, error) {
	t.Helper()
	return runCLI(t, append(args, "--config", cfg)...)
}

func mustRun(t *testing.T, cfg string, args ...string) string {
	t.Helper()
	out, err := run(t, cfg, args...)
	if err != nil {
		t.Fatalf("any-rag %v: %v\n%s", args, err, out)
	}
	return out
}

// seeded builds an admin database with two collections, one deleted document, and exports it.
func seeded(t *testing.T) (embedURL, cfg, archive, jobs string) {
	t.Helper()
	embedURL = embedStub(t)
	cfg = adminCfg(t, embedURL, "[admins]", "")
	for _, c := range []string{"notes", "wiki"} {
		mustRun(t, cfg, "collections", "create", c, "--embedder", "stub")
	}
	docs := t.TempDir()
	for name, body := range map[string]string{"alpha.md": "# Alpha\n\nThe giraffe eats acacia.\n", "beta.md": "# Beta\n\nSubmarines dive deep.\n"} {
		if err := os.WriteFile(filepath.Join(docs, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustRun(t, cfg, "ingest", docs, "--collection", "notes")
	mustRun(t, cfg, "ingest", docs, "--collection", "wiki")
	mustRun(t, cfg, "delete", "notes/alpha.md")
	jobs = mustRun(t, cfg, "jobs", "list", "-o", "json")
	archive = filepath.Join(t.TempDir(), "backup.tar.gz")
	out := mustRun(t, cfg, "admin", "export", "--out", archive)
	if !strings.Contains(out, "documents") || !strings.Contains(out, "rows") {
		t.Fatalf("export summary lacks tables and row counts: %s", out)
	}
	return embedURL, cfg, archive, jobs
}

func TestAdminRoundTripIsAFullCopy(t *testing.T) {
	embedURL, src, archive, jobs := seeded(t)
	dst := adminCfg(t, embedURL, "[admins]", "")
	if out := mustRun(t, dst, "admin", "import", archive); !strings.Contains(out, "rows") {
		t.Fatalf("import summary: %s", out)
	}
	for _, args := range [][]string{
		{"search", "submarines", "--collection", "wiki", "-o", "json"},
		{"get", "notes/alpha.md"},
		{"get", "wiki/beta.md"},
		{"collections", "list", "-o", "json"},
	} {
		if want, got := mustRun(t, src, args...), mustRun(t, dst, args...); want != got {
			t.Fatalf("any-rag %v differs after restore:\nsource:\n%s\nrestored:\n%s", args, want, got)
		}
	}
	// Every command enqueues housekeeping jobs, so the restored list must hold
	// the source's jobs as they were at export, not equal the source's later list.
	var want []struct{ ID, Kind, Status string }
	if err := json.Unmarshal([]byte(jobs), &want); err != nil || len(want) == 0 {
		t.Fatalf("source jobs: %v %v", want, err)
	}
	got := mustRun(t, dst, "jobs", "list", "-o", "json")
	for _, j := range want {
		if !strings.Contains(got, `"id": "`+j.ID+`"`) {
			t.Fatalf("job %s (%s, %s) missing after restore:\n%s", j.ID, j.Kind, j.Status, got)
		}
	}
	if out := mustRun(t, dst, "get", "notes/alpha.md"); !strings.Contains(out, "status: deleted") {
		t.Fatalf("tombstone lost: %s", out)
	}
}

func TestAdminRefusesNonAdminPrincipal(t *testing.T) {
	embedURL, _, archive, _ := seeded(t)
	for name, groups := range map[string]string{"all groups default": `["*"]`, "no admin group": "[eng]"} {
		cfg := adminCfg(t, embedURL, groups, "")
		for _, args := range [][]string{{"admin", "export", "--out", filepath.Join(t.TempDir(), "x.tar.gz")}, {"admin", "import", archive}} {
			out, err := run(t, cfg, args...)
			if err == nil || !strings.Contains(err.Error(), "not an admin") || cli.ExitCode(err) != cli.ExitRuntime {
				t.Fatalf("%s: %v: err %v (exit %d), out %s; want a not-an-admin error", name, args[:2], err, cli.ExitCode(err), out)
			}
		}
	}
}

func TestAdminImportNeedsReplaceIntoNonEmptyStore(t *testing.T) {
	embedURL, _, archive, _ := seeded(t)
	dst := adminCfg(t, embedURL, "[admins]", "")
	mustRun(t, dst, "collections", "create", "scratch", "--embedder", "stub")
	_, err := run(t, dst, "admin", "import", archive)
	if err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Fatalf("import into a non-empty store: %v, want an error naming --replace", err)
	}
	mustRun(t, dst, "admin", "import", archive, "--replace")
	out := mustRun(t, dst, "collections", "list")
	if strings.Contains(out, "scratch") || !strings.Contains(out, "wiki") {
		t.Fatalf("--replace did not wipe then restore: %s", out)
	}
}

func TestAdminRefusesRemote(t *testing.T) {
	cfg := adminCfg(t, embedStub(t), "[admins]", "remote: {url: 'http://127.0.0.1:1'}\n")
	_, err := run(t, cfg, "admin", "export", "--out", filepath.Join(t.TempDir(), "x.tar.gz"))
	if err == nil || !strings.Contains(err.Error(), "local only") || cli.ExitCode(err) != cli.ExitConfig {
		t.Fatalf("remote export: %v (exit %d), want a local-only config error", err, cli.ExitCode(err))
	}
}
