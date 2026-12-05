package postgres_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pgvector/pgvector-go"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
	"github.com/szymonrychu/any-rag/internal/store/postgres"
	"github.com/szymonrychu/any-rag/internal/store/storetest"
)

// open returns a store on its own fresh database inside the server named by
// ANY_RAG_TEST_POSTGRES_URL (CI provides it), so packages testing in parallel
// never share state. Without the variable the test is skipped.
func open(t *testing.T) store.Store {
	t.Helper()
	s, _ := openURL(t)
	return s
}

// openURL is open that also returns the database URL, for raw SQL.
func openURL(t *testing.T) (store.Store, string) {
	t.Helper()
	base := os.Getenv("ANY_RAG_TEST_POSTGRES_URL")
	if base == "" {
		t.Skip("ANY_RAG_TEST_POSTGRES_URL not set; the Postgres store is proven in CI")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	// The database name is generated here (a fixed prefix and a UUID), never
	// user input, so formatting it into the statement is safe (gosec G201).
	name := "store_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(fmt.Sprintf("CREATE DATABASE %s", name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(fmt.Sprintf("DROP DATABASE %s WITH (FORCE)", name)) })
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	s, err := postgres.Open(context.Background(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, u.String()
}

func TestConformancePart1(t *testing.T) { storetest.Run(t, open) }

// HNSW is approximate: the suite checks recall at 10 instead of exact order.
func TestConformanceVector(t *testing.T) { storetest.RunVector(t, open, false) }

// The KNN query must walk the space's partial HNSW index rather than sort a
// semijoin: the plan of the real query text over windows readers can half
// see, enough that the planner prefers the index to an exact sort without any
// enable_* switch (with a handful of chunks the exact sort is the right plan).
func TestKNNPlansAnIndexScanOnTheSpaceHNSW(t *testing.T) {
	ctx := context.Background()
	s, dbURL := openURL(t)
	const dims, windows = 16, 10000
	space, err := s.RegisterSpace(ctx, embed.Space{Provider: "stub", Model: "plan", Dims: dims}, 256)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterSpace(ctx, embed.Space{Provider: "stub", Model: "other", Dims: dims}, 256); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	col, err := s.CreateCollection(ctx, rag.Principal{TenantID: "default", Admin: true}, rag.CollectionSpec{Name: "docs"}, space)
	if err != nil {
		t.Fatal(err)
	}
	for _, seed := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO documents (id, tenant_id, collection_id, path, content_hash, origin_instance_id, status)
			SELECT 'd' || i, 'default', $1, i || '.md', 'x', 'o', 'ready' FROM generate_series(1, $2) i`, []any{col.ID, windows}},
		{`INSERT INTO document_groups (tenant_id, document_id, group_name, mode)
			SELECT 'default', 'd' || i, 'r' || i % 2, 'read' FROM generate_series(1, $1) i`, []any{windows}},
		{`INSERT INTO chunks (id, tenant_id, document_id, ordinal, kind, chunk_hash, text, start_line, end_line, start_byte, end_byte)
			SELECT 'c' || i, 'default', 'd' || i, 0, 'paragraph', 'h' || i, 't', 0, 0, 0, 0 FROM generate_series(1, $1) i`, []any{windows}},
		{`INSERT INTO embeddings (tenant_id, space_id, chunk_hash, "window", vector)
			SELECT 'default', $1, 'h' || i, 0, ARRAY(SELECT random() - 0.5 FROM generate_series(1, $2) WHERE i > 0)::halfvec
			FROM generate_series(1, $3) i`, []any{space, dims, windows}},
	} {
		if _, err := db.ExecContext(ctx, seed.sql, seed.args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, "ANALYZE"); err != nil {
		t.Fatal(err)
	}
	q := make([]float32, dims)
	q[0] = 1
	rows, err := db.QueryContext(ctx, "EXPLAIN "+postgres.KNNQuery(space, dims),
		"default", []string{"docs"}, false, `["r1"]`, pgvector.NewHalfVector(q), 40)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("Index Scan using embeddings_hnsw_%d on embeddings", space); !strings.Contains(plan.String(), want) {
		t.Errorf("KNN plan lacks %q:\n%s", want, plan.String())
	}
}
