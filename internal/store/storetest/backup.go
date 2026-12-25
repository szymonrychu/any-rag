package storetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// Dump is an export: each row as canonical JSON, per table, in export order.
type Dump struct {
	Meta store.BackupMeta
	Rows map[string][]string
	seq  []string // table of each row, in order
	all  []string
}

// Export reads every row of s.
func Export(t *testing.T, s store.Store) Dump {
	t.Helper()
	d := Dump{Rows: map[string][]string{}}
	var err error
	d.Meta, err = s.ExportBackup(context.Background(), func(table string, row map[string]any) error {
		b, err := json.Marshal(row)
		d.Rows[table] = append(d.Rows[table], string(b))
		d.seq, d.all = append(d.seq, table), append(d.all, string(b))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Import restores d into s; rows travel as JSON like in an archive.
func Import(s store.Store, d Dump) error {
	i := 0
	return s.ImportBackup(context.Background(), true, func() (string, map[string]any, error) {
		if i == len(d.all) {
			return "", nil, io.EOF
		}
		dec := json.NewDecoder(bytes.NewReader([]byte(d.all[i])))
		dec.UseNumber()
		var row map[string]any
		err := dec.Decode(&row)
		i++
		return d.seq[i-1], row, err
	})
}

// sorted is the rows of every table in a dialect-independent order.
func (d Dump) sorted() map[string][]string {
	out := map[string][]string{}
	for k, v := range d.Rows {
		out[k] = slices.Sorted(slices.Values(v))
	}
	return out
}

// populate fills every backed-up table: two tenants, history, a live and a
// collected tombstone (gc_seq), embeddings, jobs and sync peers. Vectors are
// exact in half precision, so a Postgres copy compares equal.
func populate(t *testing.T, f fixture) {
	t.Helper()
	ctx := context.Background()
	f.collection(t, f.a, "docs")
	f.collection(t, f.b, "notes")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	put := func(p rag.Principal, col, path, hash string, c rag.Chunk) {
		t.Helper()
		w := write(rag.DocRef{Collection: col, Path: path}, hash, c)
		w.Content = "# " + path + "\n\n" + c.Text + "\n"
		_, err := f.s.PutDocument(ctx, p, w)
		must(err)
	}
	put(f.a, "docs", "a.md", "h1", chunk("a1", 0, "alpha first"))
	put(f.a, "docs", "a.md", "h2", chunk("a2", 0, "alpha bravo"))
	put(f.a, "docs", "gone.md", "g1", chunk("g1", 0, "collected"))
	must(f.s.DeleteDocument(ctx, f.a, rag.DocRef{Collection: "docs", Path: "gone.md"}))
	_, err := f.s.GCTombstones(ctx, time.Now().Add(time.Hour))
	must(err)
	_, err = f.s.SetMeta(ctx, f.a, rag.MetaChange{Ref: rag.DocRef{Collection: "docs", Path: "a.md"}, Set: map[string]string{"source": "https://example.com/a"}})
	must(err)
	_, err = f.s.SetMeta(ctx, f.a, rag.MetaChange{Ref: rag.DocRef{Collection: "docs", Path: "a.md"}, Set: map[string]string{"uid": "42"}, Internal: true})
	must(err)
	put(f.a, "docs", "dead.md", "d1", chunk("d1", 0, "deleted"))
	must(f.s.DeleteDocument(ctx, f.a, rag.DocRef{Collection: "docs", Path: "dead.md"}))
	put(f.a, "docs", "b.md", "b1", chunk("b1", 0, "delta linked"))
	_, err = f.s.Link(ctx, f.a, store.Edge{From: rag.DocRef{Collection: "docs", Path: "a.md"}, To: rag.DocRef{Collection: "docs", Path: "b.md"},
		Relation: rag.RelationBuildsOn, Origin: store.OriginIngest})
	must(err)
	put(f.b, "notes", "n.md", "n1", chunk("n1", 0, "charlie note"))
	must(f.s.PutEmbeddings(ctx, f.a, f.space, []store.Embedding{{ChunkHash: "ha2", Vector: []float32{1, 0, 0}}}))
	must(f.s.PutEmbeddings(ctx, f.b, f.space, []store.Embedding{{ChunkHash: "hn1", Vector: []float32{0, 0.5, -0.25}, Start: 2, End: 9}}))
	for _, p := range []rag.Principal{f.a, f.b} {
		_, err := f.s.EnqueueJob(ctx, p, queue.Enqueue{Kind: rag.JobEmbedDocument, Collection: "docs", Payload: json.RawMessage(`{"v": 1}`), MaxAttempts: 3})
		must(err)
		must(f.s.SetSyncCursors(ctx, p, "https://peer.example.com", "docs", 4, 2))
	}
}

// RunBackup checks a full copy from a src store into a dst store and back
// (src and dst may be different dialects).
func RunBackup(t *testing.T, src, dst Opener) {
	ctx := context.Background()

	t.Run("RoundTripCopiesEveryRowAndStaysUsable", func(t *testing.T) {
		f := setup(t, src)
		populate(t, f)
		want := Export(t, f.s)
		for _, name := range store.BackupTableNames() {
			if len(want.Rows[name]) == 0 {
				t.Errorf("populate left table %s empty", name)
			}
		}
		target := setup(t, dst)
		target.collection(t, target.b, "stale")
		if err := Import(target.s, want); err != nil {
			t.Fatal(err)
		}
		got := Export(t, target.s)
		if !equalRows(got.sorted(), want.sorted()) {
			t.Fatalf("restored rows differ:\n got %v\nwant %v", got.sorted(), want.sorted())
		}
		if id, _ := target.s.InstanceID(ctx); id != want.Meta.InstanceID {
			t.Errorf("instance id = %q, want %q", id, want.Meta.InstanceID)
		}
		if doc, err := target.s.GetDocument(ctx, f.a, rag.DocRef{Collection: "docs", Path: "dead.md"}); err != nil || !doc.Deleted {
			t.Errorf("tombstone = %+v, %v", doc, err)
		}
		lex, err := target.s.Lexical(ctx, f.a, store.LexicalQuery{Collections: []string{"docs"}, Query: "bravo", K: 5})
		if err != nil || len(lex) != 1 || lex[0].ChunkID != "a2" {
			t.Errorf("lexical after import = %+v, %v", lex, err)
		}
		knn, err := target.s.KNN(ctx, f.b, store.VectorQuery{Space: f.space, Collections: []string{"notes"}, Vector: []float32{0, 1, -0.5}, K: 5})
		if err != nil || len(knn) != 1 || knn[0].ChunkID != "n1" || knn[0].Start != 2 || knn[0].End != 9 {
			t.Errorf("knn after import = %+v, %v", knn, err)
		}
		if pull, push, err := target.s.SyncCursors(ctx, f.b, "https://peer.example.com", "docs"); err != nil || pull != 4 || push != 2 {
			t.Errorf("cursors = %d %d %v", pull, push, err)
		}

		// New writes continue after the imported counters.
		before, _ := target.s.Changes(ctx, f.a, "docs", 0, 100, true)
		if _, err := target.s.PutDocument(ctx, f.a, write(rag.DocRef{Collection: "docs", Path: "new.md"}, "x1", chunk("x1", 0, "xray"))); err != nil {
			t.Fatal(err)
		}
		after, _ := target.s.Changes(ctx, f.a, "docs", 0, 100, true)
		if len(after) != len(before)+1 || after[len(after)-1].Seq <= before[len(before)-1].Seq {
			t.Errorf("feed after a new write: before %+v, after %+v", before, after)
		}
		other := testSpace
		other.Model = "fresh"
		if id, err := target.s.RegisterSpace(ctx, other, 256); err != nil || id == f.space {
			t.Errorf("new space id = %d, %v (imported space %d)", id, err, f.space)
		}

		back := src(t)
		if err := Import(back, got); err != nil {
			t.Fatal(err)
		}
		if again := Export(t, back); !equalRows(again.sorted(), want.sorted()) {
			t.Errorf("rows after the way back differ:\n got %v\nwant %v", again.sorted(), want.sorted())
		}
	})

	t.Run("ImportWithoutReplaceChecksEmptinessInsideTheTransaction", func(t *testing.T) {
		f := setup(t, dst)
		f.collection(t, f.a, "keep")
		eof := func() (string, map[string]any, error) { return "", nil, io.EOF }
		if err := f.s.ImportBackup(ctx, false, eof); !errors.Is(err, rag.ErrExists) {
			t.Fatalf("import into a store with a collection: %v, want ErrExists", err)
		}
		if cols, _ := f.s.ListCollections(ctx, f.a); len(cols) != 1 {
			t.Errorf("a refused import changed the store: collections = %+v", cols)
		}
	})

	t.Run("CancellationStopsExportAndImportBetweenRows", func(t *testing.T) {
		f := setup(t, src)
		populate(t, f)
		want := Export(t, f.s)
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		emitted := 0
		_, err := f.s.ExportBackup(cctx, func(string, map[string]any) error {
			emitted++
			cancel()
			return nil
		})
		if !errors.Is(err, context.Canceled) || emitted > 1 {
			t.Errorf("export after cancel: error %v, %d rows emitted; want context.Canceled after the first row", err, emitted)
		}
		target := setup(t, dst)
		target.collection(t, target.b, "keep")
		cctx, cancel = context.WithCancel(ctx)
		defer cancel()
		i, calls := 0, 0
		err = target.s.ImportBackup(cctx, true, func() (string, map[string]any, error) {
			calls++
			cancel()
			if i == len(want.all) {
				return "", nil, io.EOF
			}
			dec := json.NewDecoder(bytes.NewReader([]byte(want.all[i])))
			dec.UseNumber()
			var row map[string]any
			err := dec.Decode(&row)
			i++
			return want.seq[i-1], row, err
		})
		if !errors.Is(err, context.Canceled) || calls > 2 {
			t.Errorf("import after cancel: error %v, %d rows read; want context.Canceled right after the first rows", err, calls)
		}
		if cols, _ := target.s.ListCollections(ctx, target.b); len(cols) != 1 {
			t.Errorf("a cancelled import changed the store: %+v", cols)
		}
	})

	t.Run("MalformedRowsAreRejectedAndChangeNothing", func(t *testing.T) {
		f := setup(t, dst)
		f.collection(t, f.a, "keep")
		for name, d := range map[string]Dump{
			"unknown table":  {seq: []string{"nope"}, all: []string{`{}`}},
			"missing column": {seq: []string{"tenants"}, all: []string{`{"id":"t"}`}},
			"extra column":   {seq: []string{"tenants"}, all: []string{`{"id":"t","name":"t","created_at":"2026-01-01T00:00:00Z","x":1}`}},
			"out of order":   {seq: []string{"tenants", "instance"}, all: []string{`{"id":"t","name":"t","created_at":"2026-01-01T00:00:00Z"}`, `{}`}},
		} {
			if err := Import(f.s, d); !errors.Is(err, rag.ErrInvalid) {
				t.Errorf("%s: error = %v, want ErrInvalid", name, err)
			}
		}
		if cols, _ := f.s.ListCollections(ctx, f.a); len(cols) != 1 {
			t.Errorf("collections after failed imports = %+v", cols)
		}
	})
}

func equalRows(a, b map[string][]string) bool {
	for _, name := range store.BackupTableNames() {
		if !slices.Equal(a[name], b[name]) {
			return false
		}
	}
	return len(a) == len(b)
}
