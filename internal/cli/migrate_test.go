package cli_test

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/migrations"
)

type migrateOut struct {
	Driver  string `json:"driver"`
	Version int64  `json:"version"`
}

func gooseVersion(t *testing.T, driverName, dsn string) int64 {
	t.Helper()
	db, err := sql.Open(driverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var v int64
	if err := db.QueryRow("SELECT MAX(version_id) FROM goose_db_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMigrateCreatesSchemaAndExits(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ANY_RAG_TENANT", "")
	dbFile := filepath.Join(t.TempDir(), "m.db")
	cfg := cfgFile(t, "database:\n  driver: sqlite\n  url: file:"+dbFile+"\n")
	out, err := runCLI(t, "migrate", "--config", cfg, "-o", "json")
	if err != nil {
		t.Fatalf("migrate: %v (%s)", err, out)
	}
	want, err := migrations.Latest(migrations.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	var got migrateOut
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("json output %q: %v", out, err)
	}
	if got.Driver != "sqlite" || got.Version != want {
		t.Fatalf("output = %+v, want sqlite version %d", got, want)
	}
	if v := gooseVersion(t, "sqlite", "file:"+dbFile); v != want {
		t.Fatalf("goose version = %d, want %d", v, want)
	}
}

func TestMigrateTwiceIsNoop(t *testing.T) {
	t.Setenv("ANY_RAG_TENANT", "")
	dbFile := filepath.Join(t.TempDir(), "m.db")
	cfg := cfgFile(t, "database:\n  driver: sqlite\n  url: file:"+dbFile+"\n")
	first, err := runCLI(t, "migrate", "--config", cfg)
	if err != nil {
		t.Fatal(err)
	}
	second, err := runCLI(t, "migrate", "--config", cfg)
	if err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if first != second || !strings.HasPrefix(first, "migrated sqlite to version ") {
		t.Fatalf("outputs differ or malformed: %q then %q", first, second)
	}
}

func TestMigrateUsesTenantDatabase(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ANY_RAG_TENANT", "acme")
	if out, err := runCLI(t, "migrate", "--config", cfgFile(t, "log:\n  level: info\n")); err != nil {
		t.Fatalf("migrate: %v (%s)", err, out)
	}
	db := filepath.Join(home, ".local", "share", "any-rag", "tenants", "acme.db")
	if _, err := os.Stat(db); err != nil {
		t.Fatalf("tenant database not created: %v", err)
	}
}

func TestMigrateRefusesRemote(t *testing.T) {
	_, err := runCLI(t, "migrate", "--config", cfgFile(t, "remote:\n  url: https://rag.example.com\n"))
	if got := cli.ExitCode(err); got != 78 {
		t.Fatalf("exit code = %d (err %v), want 78", got, err)
	}
}

func TestMigratePostgres(t *testing.T) {
	url := os.Getenv("ANY_RAG_TEST_POSTGRES_URL")
	if url == "" {
		t.Skip("ANY_RAG_TEST_POSTGRES_URL not set; Postgres is proven in CI")
	}
	t.Setenv("ANY_RAG_TENANT", "")
	cfg := cfgFile(t, "database:\n  driver: postgres\n  url: "+url+"\n")
	out, err := runCLI(t, "migrate", "--config", cfg, "-o", "json")
	if err != nil {
		t.Fatalf("migrate: %v (%s)", err, out)
	}
	want, err := migrations.Latest(migrations.Postgres)
	if err != nil {
		t.Fatal(err)
	}
	var got migrateOut
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.Driver != "postgres" || got.Version != want {
		t.Fatalf("output = %+v, want postgres version %d", got, want)
	}
	if v := gooseVersion(t, "pgx", url); v != want {
		t.Fatalf("goose version = %d, want %d", v, want)
	}
}
