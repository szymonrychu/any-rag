package sqlite_test

import (
	"context"
	"database/sql"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/store"
	"github.com/szymonrychu/any-rag/internal/store/sqlite"
	"github.com/szymonrychu/any-rag/internal/store/storetest"
)

func open(t *testing.T) store.Store { return openWith(t) }

func openWith(t *testing.T, opts ...sqlite.Option) store.Store {
	t.Helper()
	s, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "any-rag.db"), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestConformancePart1(t *testing.T) { storetest.Run(t, open) }

func TestConformanceQueue(t *testing.T) { storetest.RunQueue(t, open) }

func TestConformanceVectorVec0(t *testing.T) { storetest.RunVector(t, open, true) }
func TestConformanceLexical(t *testing.T)    { storetest.RunLexical(t, open) }
func TestConformanceEmbedding(t *testing.T)  { storetest.RunEmbedding(t, open) }

func TestConformanceVectorBruteForce(t *testing.T) {
	storetest.RunVector(t, func(t *testing.T) store.Store { return openWith(t, sqlite.BruteForce()) }, true)
}

func TestReopenKeepsInstanceIDAndData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "any-rag.db")
	ctx := context.Background()
	first, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := first.InstanceID(ctx)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	if again, _ := second.InstanceID(ctx); again != id {
		t.Errorf("instance id after reopen = %q, want %q", again, id)
	}
}

func TestOpenRejectsInMemoryPaths(t *testing.T) {
	for _, path := range []string{":memory:", "file::memory:", "file:x?mode=memory&cache=shared"} {
		s, err := sqlite.Open(context.Background(), path)
		if err == nil {
			_ = s.Close()
			t.Errorf("Open(%q) succeeded, want an error", path)
		}
	}
}

func TestConformanceSessions(t *testing.T) { storetest.RunSessions(t, open) }

func TestConformanceBackup(t *testing.T) { storetest.RunBackup(t, open, open) }

// Every table and column of the schema is in the backup, except the derived
// ones rebuilt on import: a new migration fails here until backup covers it.
func TestBackupCoversEverySchemaTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "any-rag.db")
	s, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterSpace(context.Background(), embed.Space{Provider: "p", Model: "m", Dims: 3}, 8); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	derived := regexp.MustCompile(`^(sqlite_sequence|goose_db_version|chunks_fts.*|vec_space_.*|ui_sessions)$`)
	local := map[string]bool{"chunks.seq": true, "embeddings.id": true}
	got := map[string]bool{}
	rows, err := db.Query(`SELECT m.name || '.' || c.name FROM sqlite_master m, pragma_table_info(m.name) c WHERE m.type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			t.Fatal(err)
		}
		table, _, _ := strings.Cut(col, ".")
		if !derived.MatchString(table) && !local[col] {
			got[col] = true
		}
	}
	want := map[string]bool{}
	for _, tb := range store.BackupTables {
		for _, c := range tb.Columns {
			want[tb.Name+"."+c.Name] = true
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("schema columns %v\nbackup columns %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
}
