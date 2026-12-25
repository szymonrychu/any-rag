package migrations_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/szymonrychu/any-rag/internal/migrations"
	_ "modernc.org/sqlite"
)

var tables = []string{
	"instance", "tenants", "embedding_spaces", "collections", "documents", "document_groups",
	"chunks", "embeddings", "jobs", "changes", "sync_peers", "ui_sessions",
}

func openSQLite(t *testing.T) *sql.DB {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "a.db") + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// openPostgres returns a database from ANY_RAG_TEST_POSTGRES_URL, emptied first.
// CI provides it; without it the Postgres test is skipped.
func openPostgres(t *testing.T) *sql.DB {
	t.Helper()
	url := os.Getenv("ANY_RAG_TEST_POSTGRES_URL")
	if url == "" {
		t.Skip("ANY_RAG_TEST_POSTGRES_URL not set; Postgres migrations are proven in CI")
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("DROP SCHEMA public CASCADE; CREATE SCHEMA public"); err != nil {
		t.Fatal(err)
	}
	return db
}

// eachDriver runs fn as a subtest against a fresh migrated-or-empty database for
// every supported driver.
func eachDriver(t *testing.T, fn func(t *testing.T, db *sql.DB, driver migrations.Driver)) {
	t.Helper()
	opens := []struct {
		driver migrations.Driver
		open   func(*testing.T) *sql.DB
	}{{migrations.SQLite, openSQLite}, {migrations.Postgres, openPostgres}}
	for _, o := range opens {
		t.Run(string(o.driver), func(t *testing.T) { fn(t, o.open(t), o.driver) })
	}
}

func exists(t *testing.T, db *sql.DB, driver migrations.Driver, table string) bool {
	t.Helper()
	q := "SELECT count(*) FROM sqlite_master WHERE name = ?"
	if driver == migrations.Postgres {
		q = "SELECT count(*) FROM information_schema.tables WHERE table_name = $1"
	}
	var n int
	if err := db.QueryRow(q, table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func TestRunAppliesAllTablesFromEmpty(t *testing.T) {
	eachDriver(t, func(t *testing.T, db *sql.DB, driver migrations.Driver) {
		if _, err := migrations.Run(context.Background(), db, driver); err != nil {
			t.Fatal(err)
		}
		for _, tbl := range tables {
			if !exists(t, db, driver, tbl) {
				t.Errorf("table %s missing", tbl)
			}
		}
	})
}

func TestRunCreatesDefaultTenant(t *testing.T) {
	eachDriver(t, func(t *testing.T, db *sql.DB, driver migrations.Driver) {
		if _, err := migrations.Run(context.Background(), db, driver); err != nil {
			t.Fatal(err)
		}
		var name string
		if err := db.QueryRow("SELECT name FROM tenants WHERE id = 'default'").Scan(&name); err != nil {
			t.Fatalf("default tenant: %v", err)
		}
		if name != "default" {
			t.Errorf("default tenant name = %q", name)
		}
	})
}

func TestRunCreatesFullTextSearchStructures(t *testing.T) {
	queries := map[migrations.Driver][]struct{ name, query string }{
		migrations.SQLite: {
			{"fts table", "SELECT count(*) FROM sqlite_master WHERE name = 'chunks_fts'"},
		},
		migrations.Postgres: {
			{"tsv column", `SELECT count(*) FROM information_schema.columns
				WHERE table_schema = current_schema() AND table_name = 'chunks' AND column_name = 'tsv'`},
			{"gin index", `SELECT count(*) FROM pg_indexes
				WHERE schemaname = current_schema() AND tablename = 'chunks' AND indexdef LIKE '%USING gin (tsv)%'`},
		},
	}
	eachDriver(t, func(t *testing.T, db *sql.DB, driver migrations.Driver) {
		if _, err := migrations.Run(context.Background(), db, driver); err != nil {
			t.Fatal(err)
		}
		for _, tc := range queries[driver] {
			var n int
			if err := db.QueryRow(tc.query).Scan(&n); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if n != 1 {
				t.Errorf("%s: found %d, want 1", tc.name, n)
			}
		}
	})
}

func TestRunKeepsOneStableInstanceIDAcrossRuns(t *testing.T) {
	eachDriver(t, func(t *testing.T, db *sql.DB, driver migrations.Driver) {
		first, err := migrations.Run(context.Background(), db, driver)
		if err != nil {
			t.Fatal(err)
		}
		again, err := migrations.Run(context.Background(), db, driver)
		if err != nil {
			t.Fatal(err)
		}
		if first != again {
			t.Fatalf("instance ids differ: %s vs %s", first, again)
		}
		if len(again) != 36 || again[14] != '7' {
			t.Errorf("instance id %q is not a UUIDv7", again)
		}
	})
}

func TestRunConcurrentStartsOnPostgresShareOneInstanceID(t *testing.T) {
	db := openPostgres(t)
	ids := make([]string, 4)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := migrations.Run(context.Background(), db, migrations.Postgres)
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] || id == "" {
			t.Fatalf("instance ids differ: %v", ids)
		}
	}
}

func TestRunFromSeparateHandlesOnOneFileAllSucceed(t *testing.T) {
	// Two handles stand in for two processes; neither DSN sets busy_timeout, so
	// waiting for the other migrator must come from Run itself.
	path := filepath.Join(t.TempDir(), "shared.db")
	const n = 4
	dbs := make([]*sql.DB, n)
	for i := range dbs {
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		dbs[i] = db
	}
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i, db := range dbs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := migrations.Run(context.Background(), db, migrations.SQLite)
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("instance ids differ: %v", ids)
		}
	}
	var applied int
	if err := dbs[0].QueryRow("SELECT count(*) FROM goose_db_version WHERE version_id > 0").Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied != 13 {
		t.Errorf("applied migrations = %d, want 13 (latest)", applied)
	}
}

func TestRunOpensFileWhoseNameHoldsURISpecialCharacters(t *testing.T) {
	// "?" is not a legal Windows file name character, so it is only used elsewhere.
	name := "a#c%d.db"
	if runtime.GOOS != "windows" {
		name = "a?b#c%d.db"
	}
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	dsn := path // a plain path with no "?" is opened literally
	if runtime.GOOS != "windows" {
		dsn = (&url.URL{Scheme: "file", Path: path}).String()
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := migrations.Run(context.Background(), db, migrations.SQLite); err != nil {
		t.Fatal(err)
	}
	if !exists(t, db, migrations.SQLite, "chunks") {
		t.Error("schema missing from the named file")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), name) {
			t.Errorf("stray file %q: a wrong path was opened", e.Name())
		}
	}
}

func TestRunRejectsUnknownDriver(t *testing.T) {
	if _, err := migrations.Run(context.Background(), openSQLite(t), migrations.Driver("mysql")); err == nil {
		t.Fatal("want error")
	}
}

func TestCrossTenantReferencesAreRejected(t *testing.T) {
	eachDriver(t, func(t *testing.T, db *sql.DB, driver migrations.Driver) {
		if _, err := migrations.Run(context.Background(), db, driver); err != nil {
			t.Fatal(err)
		}
		ph := func(n int) string {
			if driver == migrations.Postgres {
				return "$" + strconv.Itoa(n)
			}
			return "?"
		}
		mustExec := func(q string, args ...any) error {
			_, err := db.Exec(q, args...)
			return err
		}
		if err := mustExec("INSERT INTO tenants (id, name) VALUES ('t2', 't2')"); err != nil {
			t.Fatal(err)
		}
		if err := mustExec("INSERT INTO embedding_spaces (space_key, provider, model, dims) VALUES ('k', 'p', 'm', 3)"); err != nil {
			t.Fatal(err)
		}
		if err := mustExec("INSERT INTO collections (id, tenant_id, name, space_id) VALUES ('c1', 'default', 'c', 1)"); err != nil {
			t.Fatal(err)
		}
		doc := "INSERT INTO documents (id, tenant_id, collection_id, path, content_hash, origin_instance_id) VALUES (" +
			ph(1) + ", " + ph(2) + ", 'c1', " + ph(3) + ", 'h', 'o')"
		if err := mustExec(doc, "d1", "default", "a.md"); err != nil {
			t.Fatalf("same-tenant document: %v", err)
		}
		if err := mustExec(doc, "d2", "t2", "b.md"); err == nil {
			t.Error("document in another tenant's collection must be rejected")
		}
		chunk := "INSERT INTO chunks (id, tenant_id, document_id, ordinal, kind, chunk_hash, text, start_line, end_line, start_byte, end_byte) " +
			"VALUES ('k1', 't2', 'd1', 0, 'paragraph', 'h', 'x', 1, 1, 0, 1)"
		if err := mustExec(chunk); err == nil {
			t.Error("chunk of another tenant's document must be rejected")
		}
	})
}

func TestChangesOutliveDeletedDocument(t *testing.T) {
	eachDriver(t, func(t *testing.T, db *sql.DB, driver migrations.Driver) {
		if _, err := migrations.Run(context.Background(), db, driver); err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{
			"INSERT INTO embedding_spaces (space_key, provider, model, dims) VALUES ('k', 'p', 'm', 3)",
			"INSERT INTO collections (id, tenant_id, name, space_id) VALUES ('c1', 'default', 'c', 1)",
			"INSERT INTO documents (id, tenant_id, collection_id, path, content_hash, origin_instance_id) VALUES ('d1', 'default', 'c1', 'a.md', 'h', 'o')",
			"INSERT INTO changes (tenant_id, collection_id, document_id, version, op) VALUES ('default', 'c1', 'd1', 2, 'delete')",
			"DELETE FROM documents WHERE id = 'd1'",
		} {
			if _, err := db.Exec(s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
		var n int
		if err := db.QueryRow("SELECT count(*) FROM changes WHERE document_id = 'd1'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("change rows after document hard delete = %d, want 1", n)
		}
		if _, err := db.Exec("DELETE FROM collections WHERE id = 'c1'"); err != nil {
			t.Fatalf("delete collection: %v", err)
		}
		if err := db.QueryRow("SELECT count(*) FROM changes WHERE collection_id = 'c1'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("change rows after collection delete = %d, want 1", n)
		}
	})
}

func TestSQLiteFTSStaysInSyncAfterVacuum(t *testing.T) {
	db := openSQLite(t)
	if _, err := migrations.Run(context.Background(), db, migrations.SQLite); err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		"INSERT INTO embedding_spaces (space_key, provider, model, dims) VALUES ('k', 'p', 'm', 3)",
		"INSERT INTO collections (id, tenant_id, name, space_id) VALUES ('c1', 'default', 'c', 1)",
		"INSERT INTO documents (id, tenant_id, collection_id, path, content_hash, origin_instance_id) VALUES ('d1', 'default', 'c1', 'a.md', 'h', 'o')",
	}
	for i, id := range []string{"zz", "mm", "aa"} {
		stmts = append(stmts, "INSERT INTO chunks (id, tenant_id, document_id, ordinal, kind, chunk_hash, text, start_line, end_line, start_byte, end_byte) "+
			"VALUES ('"+id+"', 'default', 'd1', "+string(rune('0'+i))+", 'paragraph', 'h', 'needle "+id+"', 1, 1, 0, 1)")
	}
	stmts = append(stmts, "DELETE FROM chunks WHERE id = 'zz'", "VACUUM")
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	rows, err := db.Query("SELECT c.id FROM chunks_fts f JOIN chunks c ON c.seq = f.rowid WHERE chunks_fts MATCH 'needle' ORDER BY c.id")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}
	if len(got) != 2 || got[0] != "aa" || got[1] != "mm" {
		t.Errorf("fts hits after vacuum = %v, want [aa mm]", got)
	}
}

// ftsHits returns the ids of chunks whose text matches term, sorted.
func ftsHits(t *testing.T, db *sql.DB, driver migrations.Driver, term string) []string {
	t.Helper()
	q := "SELECT c.id FROM chunks_fts f JOIN chunks c ON c.seq = f.rowid WHERE chunks_fts MATCH ? ORDER BY c.id"
	if driver == migrations.Postgres {
		q = "SELECT id FROM chunks WHERE tsv @@ plainto_tsquery('simple', $1) ORDER BY id"
	}
	rows, err := db.Query(q, term)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestUpgradeFromVersion1KeepsChunksAndFullTextSearch(t *testing.T) {
	eachDriver(t, func(t *testing.T, db *sql.DB, driver migrations.Driver) {
		ctx := context.Background()
		dialect := goose.DialectSQLite3
		if driver == migrations.Postgres {
			dialect = goose.DialectPostgres
		}
		old, err := goose.NewProvider(dialect, db, os.DirFS(string(driver)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := old.UpTo(ctx, 1); err != nil {
			t.Fatal(err)
		}
		exec := func(q string) {
			t.Helper()
			if _, err := db.Exec(q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		exec("INSERT INTO embedding_spaces (space_key, provider, model, dims) VALUES ('k', 'p', 'm', 3)")
		exec("INSERT INTO collections (id, tenant_id, name, space_id) VALUES ('c1', 'default', 'c', 1)")
		exec("INSERT INTO documents (id, tenant_id, collection_id, path, content_hash, origin_instance_id) VALUES ('d1', 'default', 'c1', 'a.md', 'h', 'o')")
		chunk := func(id string, ord int, text string) string {
			return fmt.Sprintf("INSERT INTO chunks (id, tenant_id, document_id, ordinal, kind, chunk_hash, text, start_line, end_line, start_byte, end_byte) "+
				"VALUES ('%s', 'default', 'd1', %d, 'paragraph', 'h', '%s', 1, 1, 0, 1)", id, ord, text)
		}
		exec(chunk("k1", 0, "needle one"))
		exec(chunk("k2", 1, "needle two"))
		exec(chunk("k3", 2, "other three"))
		seqs := func() map[string]int64 {
			out := map[string]int64{}
			if driver != migrations.SQLite {
				return out
			}
			rows, err := db.Query("SELECT id, seq FROM chunks")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var id string
				var seq int64
				if err := rows.Scan(&id, &seq); err != nil {
					t.Fatal(err)
				}
				out[id] = seq
			}
			return out
		}
		before := seqs()

		if _, err := migrations.Run(ctx, db, driver); err != nil {
			t.Fatal(err)
		}

		var n int
		if err := db.QueryRow("SELECT count(*) FROM chunks WHERE document_id = 'd1'").Scan(&n); err != nil || n != 3 {
			t.Fatalf("chunks after upgrade = %d (%v), want 3", n, err)
		}
		if after := seqs(); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Errorf("seq after upgrade = %v, want %v", after, before)
		}
		if got := ftsHits(t, db, driver, "needle"); fmt.Sprint(got) != "[k1 k2]" {
			t.Errorf("hits after upgrade = %v, want [k1 k2]", got)
		}
		if got := ftsHits(t, db, driver, "md"); fmt.Sprint(got) != "[k1 k2 k3]" {
			t.Errorf("document path hits after upgrade = %v, want [k1 k2 k3]", got)
		}
		exec(chunk("k4", 3, "needle four"))
		if got := ftsHits(t, db, driver, "needle"); fmt.Sprint(got) != "[k1 k2 k4]" {
			t.Errorf("hits after insert = %v, want [k1 k2 k4]", got)
		}
		exec("UPDATE chunks SET text = 'haystack' WHERE id = 'k2'")
		if got := ftsHits(t, db, driver, "needle"); fmt.Sprint(got) != "[k1 k4]" {
			t.Errorf("hits after update = %v, want [k1 k4]", got)
		}
		if got := ftsHits(t, db, driver, "haystack"); fmt.Sprint(got) != "[k2]" {
			t.Errorf("hits for updated text = %v, want [k2]", got)
		}
		exec("DELETE FROM chunks WHERE id = 'k1'")
		if got := ftsHits(t, db, driver, "needle"); fmt.Sprint(got) != "[k4]" {
			t.Errorf("hits after delete = %v, want [k4]", got)
		}
	})
}

func TestUpgradeFromVersion12QueuesFailedDocumentsAndKeepsVectorsWhole(t *testing.T) {
	eachDriver(t, func(t *testing.T, db *sql.DB, driver migrations.Driver) {
		ctx := context.Background()
		dialect, vector := goose.DialectSQLite3, "x'00000000'"
		if driver == migrations.Postgres {
			dialect, vector = goose.DialectPostgres, "'[1,0,0]'"
		}
		old, err := goose.NewProvider(dialect, db, os.DirFS(string(driver)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := old.UpTo(ctx, 12); err != nil {
			t.Fatal(err)
		}
		doc := "INSERT INTO documents (id, tenant_id, collection_id, path, content_hash, origin_instance_id, status, deleted_at) VALUES "
		for _, q := range []string{
			"INSERT INTO embedding_spaces (space_key, provider, model, dims) VALUES ('k', 'p', 'm', 3)",
			"INSERT INTO collections (id, tenant_id, name, space_id) VALUES ('c1', 'default', 'c', 1)",
			doc + "('d1', 'default', 'c1', 'a.md', 'h', 'o', 'failed', NULL)",
			doc + "('d2', 'default', 'c1', 'b.md', 'h', 'o', 'failed', CURRENT_TIMESTAMP)",
			doc + "('d3', 'default', 'c1', 'c.md', 'h', 'o', 'ready', NULL)",
			`INSERT INTO embeddings (tenant_id, space_id, chunk_hash, "window", vector) VALUES ('default', 1, 'h', 0, ` + vector + ")",
		} {
			if _, err := db.Exec(q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		if _, err := migrations.Run(ctx, db, driver); err != nil {
			t.Fatal(err)
		}
		var got string
		var start, end int
		for _, id := range []string{"d1", "d2", "d3"} {
			var status string
			if err := db.QueryRow("SELECT status FROM documents WHERE id = '" + id + "'").Scan(&status); err != nil {
				t.Fatal(err)
			}
			got += status + " "
		}
		if got != "pending failed ready " {
			t.Errorf("statuses = %q, want pending failed ready", got)
		}
		if err := db.QueryRow("SELECT start_byte, end_byte FROM embeddings").Scan(&start, &end); err != nil || start != 0 || end != 0 {
			t.Errorf("range = %d,%d, %v; want 0,0", start, end, err)
		}
	})
}
