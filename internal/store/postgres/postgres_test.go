package postgres_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pgvector/pgvector-go"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
	"github.com/szymonrychu/any-rag/internal/store/postgres"
	"github.com/szymonrychu/any-rag/internal/store/sqlite"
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
	s, err := postgres.Open(context.Background(), u.String(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, u.String()
}

func TestConformancePart1(t *testing.T) { storetest.Run(t, open) }

func TestConformanceSessions(t *testing.T) { storetest.RunSessions(t, open) }

func TestConformanceQueue(t *testing.T) { storetest.RunQueue(t, open) }

// HNSW is approximate: the suite checks recall at 10 instead of exact order.
func TestConformanceVector(t *testing.T)    { storetest.RunVector(t, open, false) }
func TestConformanceLexical(t *testing.T)   { storetest.RunLexical(t, open) }
func TestConformanceEmbedding(t *testing.T) { storetest.RunEmbedding(t, open) }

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
	// One connection, so setseed makes the random() vectors reproducible.
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(ctx, "SELECT setseed(0.42)"); err != nil {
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
		if _, err := conn.ExecContext(ctx, seed.sql, seed.args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, "ANALYZE"); err != nil {
		t.Fatal(err)
	}
	assertRecall(ctx, t, s, db, space, dims)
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

// assertRecall checks the HNSW-backed KNN against an exact scan of the same
// readable set (group r1: the odd chunks) on the 10000-window corpus.
func assertRecall(ctx context.Context, t *testing.T, s store.Store, db *sql.DB, space rag.SpaceID, dims int) {
	t.Helper()
	const queries, k = 20, 10
	reader := rag.Principal{Subject: "u", TenantID: "default", Groups: []string{"r1"}}
	r := rand.New(rand.NewPCG(7, 8))
	found := 0
	for range queries {
		q := make([]float32, dims)
		for i := range q {
			q[i] = float32(r.NormFloat64())
		}
		hits, err := s.KNN(ctx, reader, store.VectorQuery{Space: space, Collections: []string{"docs"}, Vector: q, K: k})
		if err != nil {
			t.Fatal(err)
		}
		rows, err := db.QueryContext(ctx, `SELECT c.id FROM chunks c JOIN embeddings e ON e.tenant_id = c.tenant_id AND e.chunk_hash = c.chunk_hash
			JOIN document_groups g ON g.tenant_id = c.tenant_id AND g.document_id = c.document_id AND g.group_name = 'r1'
			ORDER BY (e.vector::halfvec(`+fmt.Sprint(dims)+`)) <=> $1::halfvec(`+fmt.Sprint(dims)+`) LIMIT $2`, pgvector.NewHalfVector(q), k)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			want[id] = true
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		for _, h := range hits {
			if want[string(h.ChunkID)] {
				found++
			}
		}
	}
	if recall := float64(found) / (queries * k); recall < 0.95 {
		t.Errorf("recall at %d on 10000 windows = %.3f, want >= 0.95", k, recall)
	}
}

// The embed finalizer must find a document's chunks by document id, whatever
// the planner believes about the tenant: a tenant added after the last ANALYZE
// is absent from the statistics, and a plan driven by the tenant filter walked
// every tenant chunk (and every tenant embedding) per candidate document.
func TestFinalizerPlansADocumentIDLookupForAnUnanalyzedTenant(t *testing.T) {
	ctx := context.Background()
	s, dbURL := openURL(t)
	space, err := s.RegisterSpace(ctx, embed.Space{Provider: "stub", Model: "final", Dims: 4}, 256)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, tenant := range []string{"big", "new"} {
		if err := s.EnsureTenant(ctx, rag.TenantID(tenant)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateCollection(ctx, rag.Principal{TenantID: rag.TenantID(tenant), Admin: true}, rag.CollectionSpec{Name: "docs"}, space); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(tenant string, docs, perDoc int) {
		t.Helper()
		for _, q := range []string{
			`INSERT INTO documents (id, tenant_id, collection_id, path, content_hash, origin_instance_id, status)
				SELECT $1 || i, $1, (SELECT id FROM collections WHERE tenant_id = $1), i || '.md', 'x', 'o', 'pending' FROM generate_series(1, $2) i`,
			`INSERT INTO chunks (id, tenant_id, document_id, ordinal, kind, chunk_hash, text, start_line, end_line, start_byte, end_byte)
				SELECT $1 || i || '#' || j, $1, $1 || i, j, 'paragraph', $1 || i || '#' || j, 't', 0, 0, 0, 0
				FROM generate_series(1, $2) i, generate_series(0, $3 - 1) j`,
		} {
			args := []any{tenant, docs}
			if strings.Contains(q, "$3") {
				args = append(args, perDoc)
			}
			if _, err := db.ExecContext(ctx, q, args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	seed("big", 2000, 5)
	if _, err := db.ExecContext(ctx, "ANALYZE"); err != nil {
		t.Fatal(err)
	}
	seed("new", 200, 5) // after the ANALYZE: absent from the statistics
	hashes := []string{"new1#0", "new2#0"}
	for _, scoped := range []bool{true, false} {
		q := "EXPLAIN " + postgres.FinalizeQuery(scoped)
		args := []any{"new", space}
		if scoped {
			args = append(args, hashes)
		}
		rows, err := db.QueryContext(ctx, q, args...)
		if err != nil {
			t.Fatal(err)
		}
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
		_ = rows.Close()
		if !strings.Contains(plan.String(), "chunks_document_id_ordinal_key") || strings.Contains(plan.String(), "chunks_hash") {
			t.Errorf("finalizer (scoped=%v) must look chunks up by document id, not by tenant:\n%s", scoped, plan.String())
		}
	}
}

// ListChunks resolves its document once by the unique path key. A subquery
// correlated with chunks runs once per chunk of the tenant.
func TestListChunksLooksTheDocumentUpOnce(t *testing.T) {
	_, u := openURL(t)
	db, err := sql.Open("pgx", u)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query("EXPLAIN (COSTS OFF) "+postgres.ListChunksQuery(), "default", "docs", "a.md", false, `["g"]`)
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
	if !strings.Contains(plan.String(), "InitPlan") {
		t.Errorf("the document lookup must not be correlated with chunks:\n%s", plan.String())
	}
}

// An english collection stems words at query time (run finds running) where a
// simple one matches exact words only, and an unknown language is rejected.
func TestLexicalHonoursTheCollectionLanguage(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	p := rag.Principal{Subject: "u", TenantID: "default", Admin: true}
	space, err := s.RegisterSpace(ctx, embed.Space{Provider: "stub", Model: "lang", Dims: 2}, 256)
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"simple", "english"} {
		if _, err := s.CreateCollection(ctx, p, rag.CollectionSpec{Name: lang, FTSLanguage: lang}, space); err != nil {
			t.Fatal(err)
		}
		w := store.DocumentWrite{Ref: rag.DocRef{Collection: lang, Path: "a.md"}, ContentHash: "a", OriginInstanceID: "o",
			Chunks: []rag.Chunk{{ID: rag.ChunkID(lang), Kind: rag.KindParagraph, ChunkHash: lang, Text: "the runners were running"}}}
		if _, err := s.PutDocument(ctx, p, w); err != nil {
			t.Fatal(err)
		}
	}
	for lang, want := range map[string]int{"simple": 0, "english": 1} {
		hits, err := s.Lexical(ctx, p, store.LexicalQuery{Collections: []string{lang}, Query: "run", K: 5})
		if err != nil || len(hits) != want {
			t.Errorf("%s: hits = %v, %v; want %d", lang, hits, err, want)
		}
	}
	both, err := s.Lexical(ctx, p, store.LexicalQuery{Collections: []string{"simple", "english"}, Query: "running", K: 5})
	if err != nil || len(both) != 2 {
		t.Errorf("both collections: hits = %v, %v; want 2", both, err)
	}
	if _, err := s.CreateCollection(ctx, p, rag.CollectionSpec{Name: "bad", FTSLanguage: "klingon"}, space); err == nil {
		t.Error("CreateCollection accepted an unknown fts_language")
	}
}

// The lexical query must walk the GIN index on chunks.tsv: the plan of the real query text over a corpus where
// the searched word is rare, without any enable_* switch.
func TestLexicalPlansAnIndexScanOnTheTsvGIN(t *testing.T) {
	ctx := context.Background()
	s, dbURL := openURL(t)
	const chunks = 10000
	space, err := s.RegisterSpace(ctx, embed.Space{Provider: "stub", Model: "lex", Dims: 2}, 256)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateCollection(ctx, rag.Principal{TenantID: "default", Admin: true}, rag.CollectionSpec{Name: "docs"}, space); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, seed := range []string{
		`INSERT INTO documents (id, tenant_id, collection_id, path, content_hash, origin_instance_id, status)
			SELECT 'd' || i, 'default', c.id, i || '.md', 'x', 'o', 'ready' FROM generate_series(1, ` + fmt.Sprint(chunks) + `) i, collections c`,
		`INSERT INTO chunks (id, tenant_id, document_id, ordinal, kind, chunk_hash, text, start_line, end_line, start_byte, end_byte)
			SELECT 'c' || i, 'default', 'd' || i, 0, 'paragraph', 'h' || i,
			'filler word' || i || CASE WHEN i % 500 = 0 THEN ' needle' ELSE '' END, 0, 0, 0, 0 FROM generate_series(1, ` + fmt.Sprint(chunks) + `) i`,
		"ANALYZE",
	} {
		if _, err := db.ExecContext(ctx, seed); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.QueryContext(ctx, "EXPLAIN "+postgres.LexicalQuery(), "default", []string{"docs"}, true, "[]", "needle", 10)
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
	if !strings.Contains(plan.String(), "chunks_tsv") {
		t.Errorf("lexical plan does not use the GIN index chunks_tsv:\n%s", plan.String())
	}
}

// With the one connection of a capped pool pinned by the job listener, a query
// gives up after the acquire timeout instead of waiting for its context.
func TestAFullPoolFailsAfterTheAcquireTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, dbURL := openURL(t)
	s, err := postgres.Open(ctx, dbURL, 1, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() }) // releases the listener's connection too
	if _, err := s.JobWakeups(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListCollections(context.Background(), rag.Principal{TenantID: "default"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("query on a full pool = %v, want context.DeadlineExceeded", err)
	}
}

// A job enqueued through another connection pool (another replica) wakes a
// worker sleeping on an hour-long poll: only LISTEN/NOTIFY can cross stores.
func TestNotifyWakesAWorkerOfAnotherStore(t *testing.T) {
	ctx := context.Background()
	a, dbURL := openURL(t)
	b, err := postgres.Open(ctx, dbURL, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	got := make(chan rag.JobID, 1)
	lb := storetest.NewListening(a)
	w := &queue.Worker{Backend: lb, Name: "w", Lease: time.Minute, Poll: time.Hour,
		Handlers: map[rag.JobKind]queue.Handler{rag.JobEmbedDocument: func(_ context.Context, j queue.Claimed) error { got <- j.ID; return nil }}}
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = w.Run(rctx, 1); close(done) }()
	defer func() { cancel(); <-done }()
	<-lb.Ready // LISTEN is established, a later NOTIFY cannot be missed
	id, err := b.EnqueueJob(ctx, rag.Principal{TenantID: "default"}, queue.Enqueue{Kind: rag.JobEmbedDocument, Payload: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case j := <-got:
		if j != id {
			t.Fatalf("ran %s, want %s", j, id)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("NOTIFY from another store did not wake the worker")
	}
}

// Change writes serialise per collection: a transaction holding the
// collection's changes lock stalls writes to that collection only, and once it
// commits the cursor feed lists every change in order with none skipped.
func TestChangeWritesSerialisePerCollection(t *testing.T) {
	ctx := context.Background()
	s, dbURL := openURL(t)
	space, err := s.RegisterSpace(ctx, embed.Space{Provider: "stub", Model: "lock", Dims: 16}, 256)
	if err != nil {
		t.Fatal(err)
	}
	admin := rag.Principal{TenantID: "default", Admin: true}
	ids := map[string]rag.CollectionID{}
	for _, name := range []string{"c1", "c2"} {
		col, err := s.CreateCollection(ctx, admin, rag.CollectionSpec{Name: name}, space)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = col.ID
	}
	put := func(col, path, hash string) error {
		_, err := s.PutDocument(ctx, admin, store.DocumentWrite{Ref: rag.DocRef{Collection: col, Path: path},
			ContentHash: hash, OriginInstanceID: "origin", SizeBytes: 1})
		return err
	}
	if err := put("c1", "before.md", "h0"); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	txA, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = txA.Rollback() })
	// The key addChange takes for c1.
	if _, err := txA.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1 || '/' || $2))",
		"any-rag changes", "default/"+string(ids["c1"])); err != nil {
		t.Fatal(err)
	}
	// A write to another collection commits while A is open.
	if err := put("c2", "other.md", "h1"); err != nil {
		t.Fatalf("write to c2 while c1 is locked: %v", err)
	}
	// A write to c1 blocks on the lock.
	c1Done := make(chan error, 1)
	go func() { c1Done <- put("c1", "after.md", "h2") }()
	storetest.WaitFor(t, func() bool {
		var n int
		err := db.QueryRowContext(ctx,
			"SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND wait_event = 'advisory' AND datname = current_database()").Scan(&n)
		return err == nil && n > 0
	}, "the c1 write to wait on the advisory lock")
	select {
	case err := <-c1Done:
		t.Fatalf("c1 write finished while the lock was held: %v", err)
	default:
	}
	if err := txA.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-c1Done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("c1 write did not proceed after the lock was released")
	}
	all, err := s.Changes(ctx, admin, "c1", 0, 0, false)
	if err != nil || len(all) != 2 {
		t.Fatalf("c1 changes = %+v (%v), want 2", all, err)
	}
	var paged []int64
	var cursor int64
	for {
		page, err := s.Changes(ctx, admin, "c1", cursor, 1, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		paged = append(paged, page[0].Seq)
		cursor = page[0].Seq
	}
	if len(paged) != len(all) || paged[0] != all[0].Seq || paged[1] != all[1].Seq || paged[0] >= paged[1] {
		t.Fatalf("cursor paging saw %v, full feed %+v", paged, all)
	}
}

func TestConformanceBackup(t *testing.T) { storetest.RunBackup(t, open, open) }

// A SQLite backup restores into Postgres and back unchanged.
func TestBackupAcrossDialects(t *testing.T) {
	if os.Getenv("ANY_RAG_TEST_POSTGRES_URL") == "" {
		t.Skip("ANY_RAG_TEST_POSTGRES_URL not set; the Postgres store is proven in CI")
	}
	lite := func(t *testing.T) store.Store {
		s, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "any-rag.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	storetest.RunBackup(t, lite, open)
}

// Every table and column of the schema is in the backup, except the derived
// ones rebuilt on import: a new migration fails here until backup covers it.
func TestBackupCoversEverySchemaTable(t *testing.T) {
	_, u := openURL(t)
	db, err := sql.Open("pgx", u)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	got := map[string]bool{}
	rows, err := db.Query(`SELECT c.table_name || '.' || c.column_name FROM information_schema.columns c
		JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name
		WHERE c.table_schema = current_schema() AND t.table_type = 'BASE TABLE' AND c.table_name NOT IN ('goose_db_version', 'ui_sessions')`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			t.Fatal(err)
		}
		if col != "chunks.tsv" {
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
