package engine_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/szymonrychu/any-rag/internal/backup"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/migrations"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

func admin(e interface{ LocalPrincipal() rag.Principal }) rag.Principal {
	p := e.LocalPrincipal()
	p.Admin = true
	return p
}

func TestFullBackupRestoresIntoANonEmptyStoreOnlyWithReplace(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	src := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	if _, err := src.Ingest(ctx, src.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	if err := src.DeleteDocument(ctx, src.LocalPrincipal(), rag.DocRef{Collection: "docs", Path: "cats.md"}); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	rep, err := src.AdminExport(ctx, admin(src), &archive)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Dialect != "sqlite" || rep.Rows["documents"] != 2 || rep.Rows["embeddings"] == 0 {
		t.Errorf("export report = %+v", rep)
	}
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			dst := open(t, stubConfig(db(t), "a"), &n)
			if _, err := dst.AdminImport(ctx, admin(dst), bytes.NewReader(archive.Bytes()), false); !errors.Is(err, rag.ErrExists) {
				t.Fatalf("import into a store with a collection: %v, want ErrExists", err)
			}
			if _, err := dst.AdminImport(ctx, admin(dst), bytes.NewReader(archive.Bytes()), true); err != nil {
				t.Fatal(err)
			}
			p := dst.LocalPrincipal()
			hits, err := dst.Search(ctx, p, rag.SearchRequest{Query: "postman bark"})
			if err != nil || len(hits) == 0 || hits[0].Path != "dogs.md" {
				t.Errorf("search after restore = %+v, %v", hits, err)
			}
			if doc, err := dst.GetDocument(ctx, p, rag.DocRef{Collection: "docs", Path: "cats.md"}); err != nil || !doc.Deleted {
				t.Errorf("tombstone after restore = %+v, %v", doc, err)
			}
		})
	}
}

// AllGroups (the default local principal) bypasses document ACLs within one
// tenant but is not an admin: a full backup spans every tenant.
func TestFullBackupNeedsAnAdminPrincipal(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	p := e.LocalPrincipal()
	if !p.AllGroups || p.Admin {
		t.Fatalf("local principal = %+v, want AllGroups without Admin", p)
	}
	var buf bytes.Buffer
	if _, err := e.AdminExport(ctx, p, &buf); !errors.Is(err, rag.ErrForbidden) {
		t.Errorf("export error = %v, want ErrForbidden", err)
	}
	if _, err := e.AdminImport(ctx, p, &buf, true); !errors.Is(err, rag.ErrForbidden) {
		t.Errorf("import error = %v, want ErrForbidden", err)
	}
}

func TestFullBackupOfAnotherSchemaVersionIsRefused(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	latest, err := migrations.Latest(migrations.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []int64{latest + 1, latest - 1} {
		var buf bytes.Buffer
		if err := backup.NewWriter(&buf, nil).Close(backup.Manifest{Dialect: "sqlite", SchemaVersion: v}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.AdminImport(ctx, admin(e), &buf, true); !errors.Is(err, rag.ErrInvalid) {
			t.Errorf("schema %d (binary %d): error = %v, want ErrInvalid", v, latest, err)
		}
	}
	if cols, _ := e.ListCollections(ctx, e.LocalPrincipal()); len(cols) != 1 {
		t.Errorf("collections after refused imports = %+v", cols)
	}
}

func openWith(t *testing.T, cfg config.Config, n *atomic.Int64, opts ...engine.Option) *engine.Engine {
	t.Helper()
	opts = append(opts, engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) {
		return stub{model: c.Model, embedded: n}, nil
	}))
	e, err := engine.New(context.Background(), &cfg, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

// A store opened without reconcile does not create the configured collections,
// so a fresh one is empty and imports without replace.
func TestWithoutReconcileLeavesAFreshStoreEmptyForImport(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	src := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	if _, err := src.Ingest(ctx, src.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if _, err := src.AdminExport(ctx, admin(src), &archive); err != nil {
		t.Fatal(err)
	}
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			dst := openWith(t, stubConfig(db(t), "a"), &n, engine.WithoutReconcile())
			if cols, err := dst.ListCollections(ctx, dst.LocalPrincipal()); err != nil || len(cols) != 0 {
				t.Fatalf("collections of a fresh store = %+v, %v", cols, err)
			}
			if _, err := dst.AdminImport(ctx, admin(dst), bytes.NewReader(archive.Bytes()), false); err != nil {
				t.Fatalf("import without replace: %v", err)
			}
			if _, err := dst.AdminImport(ctx, admin(dst), bytes.NewReader(archive.Bytes()), false); !errors.Is(err, rag.ErrExists) {
				t.Fatalf("second import without replace: %v, want ErrExists", err)
			}
		})
	}
}

func TestExportSpoolsInTheChosenDirectory(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	dir := t.TempDir()
	e := openWith(t, stubConfig(databases(t)["sqlite"](t), "a"), &n, engine.WithSpoolDir(dir))
	if _, err := e.Ingest(ctx, e.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	w := &spoolProbe{dir: dir}
	if _, err := e.AdminExport(ctx, admin(e), w); err != nil {
		t.Fatal(err)
	}
	if !w.sawSpool {
		t.Error("no spool file appeared in the chosen directory during export")
	}
}

// spoolProbe records whether the spool directory held files when the archive
// started streaming (the spools exist until Close finishes).
type spoolProbe struct {
	dir      string
	sawSpool bool
}

func (w *spoolProbe) Write(p []byte) (int, error) {
	if !w.sawSpool {
		ents, _ := os.ReadDir(w.dir)
		w.sawSpool = len(ents) > 0
	}
	return len(p), nil
}

func exported(t *testing.T) []byte {
	t.Helper()
	var n atomic.Int64
	src := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	if _, err := src.Ingest(context.Background(), src.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if _, err := src.AdminExport(context.Background(), admin(src), &archive); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

func TestImportRefusesAnArchiveWithAnotherTableSetAndKeepsTheStore(t *testing.T) {
	ctx := context.Background()
	good := exported(t)
	rd, err := backup.NewReader(ctx, bytes.NewReader(good), backup.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	all := store.BackupTableNames()
	for name, tables := range map[string][]string{"missing table": all[:len(all)-1], "extra table": append(slices.Clone(all), "bogus"), "no tables": nil} {
		var buf bytes.Buffer
		w := backup.NewWriter(&buf, tables)
		if err := w.Close(rd.Manifest); err != nil {
			t.Fatal(err)
		}
		var n atomic.Int64
		dst := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
		if _, err := dst.Ingest(ctx, dst.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := dst.AdminImport(ctx, admin(dst), &buf, true); !errors.Is(err, rag.ErrInvalid) {
			t.Errorf("%s: import = %v, want ErrInvalid", name, err)
		}
		if cols, err := dst.ListCollections(ctx, dst.LocalPrincipal()); err != nil || len(cols) == 0 || cols[0].Name != "docs" {
			t.Errorf("%s: store after the refused import = %+v, %v", name, cols, err)
		}
	}
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

func TestImportKeepsReadErrorsAndCancellationOutOfErrInvalid(t *testing.T) {
	ctx := context.Background()
	good := exported(t)
	var n atomic.Int64
	dst := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	eio := errors.New("input/output error")
	_, err := dst.AdminImport(ctx, admin(dst), io.MultiReader(bytes.NewReader(good[:len(good)/2]), failingReader{eio}), true)
	if !errors.Is(err, eio) || errors.Is(err, rag.ErrInvalid) {
		t.Errorf("import with a failing source = %v, want the I/O error and not ErrInvalid", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := dst.AdminImport(cctx, admin(dst), bytes.NewReader(good), true); !errors.Is(err, context.Canceled) || errors.Is(err, rag.ErrInvalid) {
		t.Errorf("cancelled import = %v, want context.Canceled and not ErrInvalid", err)
	}
	_, err = dst.AdminImport(ctx, admin(dst), strings.NewReader("not an archive"), true)
	if !errors.Is(err, rag.ErrInvalid) {
		t.Errorf("garbage import = %v, want ErrInvalid", err)
	}
}

// cancelOnSpool reports itself cancelled (Err only; Done never fires, so
// database/sql keeps running) once the spool dir holds a file: the export is
// then cancelled mid-way, after its first rows are written.
type cancelOnSpool struct {
	context.Context
	dir string
}

func (c cancelOnSpool) Err() error {
	if ents, _ := os.ReadDir(c.dir); len(ents) > 0 {
		return context.Canceled
	}
	return nil
}

func TestExportCancelledMidwayLeavesNoSpoolFiles(t *testing.T) {
	dir := t.TempDir()
	var n atomic.Int64
	e := openWith(t, stubConfig(databases(t)["sqlite"](t), "a"), &n, engine.WithSpoolDir(dir))
	if _, err := e.Ingest(context.Background(), e.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	ctx := cancelOnSpool{Context: context.Background(), dir: dir}
	if _, err := e.AdminExport(ctx, admin(e), io.Discard); !errors.Is(err, context.Canceled) {
		t.Errorf("export cancelled mid-way = %v, want context.Canceled", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("spool files left behind: %v", left)
	}
}
