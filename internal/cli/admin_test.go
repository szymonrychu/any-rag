package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/cli"
)

// adminCfg is a config over its own SQLite file; groups is the local principal's groups.
func adminCfg(t *testing.T, embedURL, groups, extra string) string {
	t.Helper()
	return adminCfgAt(t, filepath.ToSlash(filepath.Join(t.TempDir(), "a.db")), embedURL, groups, extra)
}

// adminCfgAt is adminCfg over the SQLite file db, so two configs (two tenants) can share one database.
func adminCfgAt(t *testing.T, db, embedURL, groups, extra string) string {
	t.Helper()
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

// TestAdminRoundTripKeepsEveryTable seeds what the basic round trip cannot:
// a second tenant, document history (a second version), sync cursors (a pull
// and an unpushed local edit) and the instance id. Each is observable only if
// its table survived export and import: dropping tenants, changes, sync_peers
// or instance from store.BackupTables fails an assertion below.
func TestAdminRoundTripKeepsEveryTable(t *testing.T) {
	isolateUserConfig(t)
	base, iss := syncServer(t)
	t.Setenv("ANY_RAG_REMOTE__TOKEN", iss.Token(t, map[string]any{"groups": []string{"w", "r"}}))
	stub := embedStub(t)
	feeder := newPeer(t, stub)
	feeder.put("remote.md", "# Remote\n\nfrom the server\n")
	feeder.must("push", "--remote", base, "--collection", "docs")

	srcDB := filepath.ToSlash(filepath.Join(t.TempDir(), "src.db"))
	dstDB := filepath.ToSlash(filepath.Join(t.TempDir(), "dst.db"))
	const docs = "collections:\n  - {name: docs, embedder: stub}\n"
	const other = "tenancy: {default_tenant: other}\n"
	src, dst := adminCfgAt(t, srcDB, stub, "[admins]", docs), adminCfgAt(t, dstDB, stub, "[admins]", docs)
	srcOther, dstOther := adminCfgAt(t, srcDB, stub, "[admins]", other), adminCfgAt(t, dstDB, stub, "[admins]", other)
	pull := []string{"pull", "--remote", base, "--collection", "docs"}
	push := []string{"push", "--remote", base, "--collection", "docs"}

	mustRun(t, src, pull...) // sync cursor of the default tenant
	edit := filepath.Join(t.TempDir(), "remote.md")
	if err := os.WriteFile(edit, []byte("# Remote\n\nedited locally\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustRun(t, src, "ingest", edit, "--collection", "docs", "--path", "remote.md") // version 2, not pushed
	mustRun(t, srcOther, "collections", "create", "private", "--embedder", "stub")
	note := filepath.Join(t.TempDir(), "n.md")
	if err := os.WriteFile(note, []byte("# Private\n\nsecond tenant data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustRun(t, srcOther, "ingest", note, "--collection", "private")

	archive := filepath.Join(t.TempDir(), "all.tar.gz")
	var exp, imp struct {
		InstanceID string `json:"instance_id"`
	}
	if err := json.Unmarshal([]byte(mustRun(t, src, "admin", "export", "--out", archive, "-o", "json")), &exp); err != nil || exp.InstanceID == "" {
		t.Fatalf("export report: %+v %v", exp, err)
	}
	if err := json.Unmarshal([]byte(mustRun(t, dst, "admin", "import", archive, "-o", "json")), &imp); err != nil || imp.InstanceID != exp.InstanceID {
		t.Fatalf("restored instance id %q (%v), want the source's %q", imp.InstanceID, err, exp.InstanceID)
	}

	for _, c := range []struct {
		name     string
		src, dst string
		args     []string
	}{
		{"second tenant collections", srcOther, dstOther, []string{"collections", "list", "-o", "json"}},
		{"second tenant document", srcOther, dstOther, []string{"get", "private/n.md", "-o", "json"}},
		{"second tenant search", srcOther, dstOther, []string{"search", "tenant", "--collection", "private", "-o", "json"}},
		{"version history", src, dst, []string{"get", "docs/remote.md", "-o", "json"}},
	} {
		if want, got := mustRun(t, c.src, c.args...), mustRun(t, c.dst, c.args...); want != got {
			t.Fatalf("%s differs after restore:\nsource:\n%s\nrestored:\n%s", c.name, want, got)
		}
	}
	if out := mustRun(t, dst, "get", "docs/remote.md", "-o", "json"); !strings.Contains(out, `"version": 2`) {
		t.Fatalf("restored document lost its second version: %s", out)
	}
	// The pull cursor survived: nothing is re-read. The change feed and push
	// cursor survived: the unpushed local edit is still the one change to send.
	wantReport(t, mustRun(t, dst, pull...), "pulled docs: applied 0, skipped 0")
	wantReport(t, mustRun(t, dst, push...), "pushed docs: applied 1")
	// The restored database is the same instance: a document written after the
	// restore carries the source's instance id as its origin.
	after := filepath.Join(t.TempDir(), "after.md")
	if err := os.WriteFile(after, []byte("# After\n\nwritten after restore\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	origin := func(cfg string) string {
		mustRun(t, cfg, "ingest", after, "--collection", "docs")
		var d struct {
			Origin string `json:"origin_instance_id"`
		}
		if err := json.Unmarshal([]byte(mustRun(t, cfg, "get", "docs/after.md", "-o", "json")), &d); err != nil || d.Origin == "" {
			t.Fatalf("origin instance id: %q %v", d.Origin, err)
		}
		return d.Origin
	}
	if want, got := origin(src), origin(dst); want != got || got != exp.InstanceID {
		t.Fatalf("restored instance writes as %q, source as %q, archive says %q; want all equal", got, want, exp.InstanceID)
	}
}

func TestAdminExportCancelledLeavesNothingBehind(t *testing.T) {
	cfg := adminCfg(t, embedStub(t), "[admins]", "")
	dir := t.TempDir()
	out := filepath.Join(dir, "x.tar.gz")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	root := cli.NewRootCmd()
	root.SetArgs([]string{"admin", "export", "--out", out, "--config", cfg})
	if err := root.ExecuteContext(ctx); err == nil {
		t.Fatal("export with a cancelled context succeeded")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("a cancelled export left %d files behind: %v", len(left), left)
	}
}

func TestAdminNonAdminCreatesNoFile(t *testing.T) {
	cfg := adminCfg(t, embedStub(t), "[eng]", "")
	dir := t.TempDir()
	if _, err := run(t, cfg, "admin", "export", "--out", filepath.Join(dir, "x.tar.gz")); err == nil {
		t.Fatal("non-admin export succeeded")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("a refused export touched the directory: %v", left)
	}
	_, err := run(t, cfg, "admin", "import", filepath.Join(dir, "missing.tar.gz"))
	if err == nil || !strings.Contains(err.Error(), "not an admin") {
		t.Fatalf("non-admin import of a missing file: %v, want the admin refusal first", err)
	}
}

func TestAdminNonAdminDoesNotCreateTheDatabase(t *testing.T) {
	db := filepath.Join(t.TempDir(), "never.db")
	cfg := adminCfgAt(t, filepath.ToSlash(db), embedStub(t), "[eng]", "")
	for _, args := range [][]string{{"admin", "export", "--out", filepath.Join(t.TempDir(), "x.tar.gz")}, {"admin", "import", filepath.Join(t.TempDir(), "missing.tar.gz")}} {
		if _, err := run(t, cfg, args...); err == nil || !strings.Contains(err.Error(), "not an admin") {
			t.Fatalf("%v: %v, want the admin refusal", args[:2], err)
		}
	}
	if left, _ := filepath.Glob(db + "*"); len(left) != 0 {
		t.Fatalf("a refused admin run created database files: %v", left)
	}
}

func TestAdminExportFailureRemovesTheTempFile(t *testing.T) {
	_, cfg, _, _ := seeded(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	// A non-empty directory at --out makes the final rename fail after the
	// archive was fully written to its temp file.
	if err := os.MkdirAll(filepath.Join(out, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, cfg, "admin", "export", "--out", out); err == nil {
		t.Fatal("export over a non-empty directory succeeded")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != "out" {
		t.Fatalf("export left %v beside --out, want only the original", ents)
	}
}

func TestCancellationRestoresDefaultSignalHandling(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	cli.StopOnDone(ctx, func() { close(stopped) })
	select {
	case <-stopped:
		t.Fatal("stop called before cancellation")
	default:
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("stop not called after the context was cancelled")
	}
}
