package engine_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"

	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// exportAll reads the whole change feed of docs.
func exportAll(t *testing.T, e *engine.Engine) []byte {
	t.Helper()
	rc, err := e.Changes(context.Background(), e.LocalPrincipal(), rag.ChangesRequest{Collection: "docs"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rc)
	if err != nil || rc.Close() != nil {
		t.Fatal(err)
	}
	return b
}

// TestExportImportRoundTrip moves a collection between two databases of every
// driver pair: documents arrive searchable and a tombstone does not resurrect;
// vectors travel when the embedding space matches and are recomputed when it
// does not.
func TestExportImportRoundTrip(t *testing.T) {
	dbs := databases(t)
	pairs := []struct{ from, to string }{{"sqlite", "sqlite"}, {"postgres", "sqlite"}, {"sqlite", "postgres"}}
	for _, pair := range pairs {
		for _, tc := range []struct {
			name, toModel string
			reembeds      bool
		}{{"same space", "a", false}, {"mismatched space", "b", true}} {
			t.Run(pair.from+" to "+pair.to+" "+tc.name, func(t *testing.T) {
				ctx := context.Background()
				var embeddedSrc, embeddedDst atomic.Int64
				src := open(t, stubConfig(dbs[pair.from](t), "a"), &embeddedSrc)
				sp := src.LocalPrincipal()
				files := append([]rag.IngestFile{{Path: "gone.md", Content: []byte("# Gone\n\nTemporary note.\n")}}, corpus...)
				if _, err := src.Ingest(ctx, sp, rag.IngestRequest{Collection: "docs", Files: files, Wait: true}); err != nil {
					t.Fatal(err)
				}
				if err := src.DeleteDocument(ctx, sp, rag.DocRef{Collection: "docs", Path: "gone.md"}); err != nil {
					t.Fatal(err)
				}

				dst := open(t, stubConfig(dbs[pair.to](t), tc.toModel), &embeddedDst)
				dp := dst.LocalPrincipal()
				rep, err := dst.Apply(ctx, dp, io.NopCloser(bytes.NewReader(exportAll(t, src))), rag.ApplyOptions{Collection: "docs", Wait: true})
				if err != nil || rep.Applied != 2 || rep.Skipped != 1 {
					t.Fatalf("Apply = %+v, %v; want 2 applied (documents) and 1 skipped (tombstone of an unknown document)", rep, err)
				}
				for _, mode := range []rag.SearchMode{rag.SearchLexical, rag.SearchVector} {
					hits, err := dst.Search(ctx, dp, rag.SearchRequest{Query: "postman bark", Mode: mode})
					if err != nil || len(hits) == 0 || hits[0].Path != "dogs.md" {
						t.Fatalf("%s search after import = %+v, %v; want dogs.md first", mode, hits, err)
					}
				}
				want, _ := src.GetDocument(ctx, sp, rag.DocRef{Collection: "docs", Path: "cats.md"})
				got, err := dst.GetDocument(ctx, dp, rag.DocRef{Collection: "docs", Path: "cats.md"})
				if err != nil || got.ContentHash != want.ContentHash || got.Status != rag.DocReady {
					t.Fatalf("imported cats.md = %+v, %v; want ready with hash %s", got, err, want.ContentHash)
				}
				if _, err := dst.GetDocument(ctx, dp, rag.DocRef{Collection: "docs", Path: "gone.md"}); !errors.Is(err, rag.ErrNotFound) {
					t.Fatalf("tombstoned gone.md arrived: %v", err)
				}
				if reembedded := embeddedDst.Load() > 0; reembedded != tc.reembeds {
					t.Fatalf("destination embedded %d texts, want re-embedding = %v", embeddedDst.Load(), tc.reembeds)
				}
			})
		}
	}
}

func TestApplyTombstoneDeletesAndRerunIsIdempotent(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	a := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	b := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	ap, bp := a.LocalPrincipal(), b.LocalPrincipal()
	if _, err := a.Ingest(ctx, ap, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	apply := func(feed []byte) rag.ApplyReport {
		t.Helper()
		rep, err := b.Apply(ctx, bp, io.NopCloser(bytes.NewReader(feed)), rag.ApplyOptions{Collection: "docs", Wait: true})
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	first := exportAll(t, a)
	apply(first)
	if rep := apply(first); rep.Applied != 0 || rep.Skipped != 2 {
		t.Fatalf("re-applying the same records = %+v, want all skipped", rep)
	}
	if err := a.DeleteDocument(ctx, ap, rag.DocRef{Collection: "docs", Path: "cats.md"}); err != nil {
		t.Fatal(err)
	}
	if rep := apply(exportAll(t, a)); rep.Applied != 1 {
		t.Fatalf("applying the delete = %+v, want 1 applied", rep)
	}
	if d, err := b.GetDocument(ctx, bp, rag.DocRef{Collection: "docs", Path: "cats.md"}); err != nil || !d.Deleted {
		t.Fatalf("cats.md after delete = %+v, %v; want a tombstone", d, err)
	}
}

func TestApplyRejectsRecordsWithoutManifest(t *testing.T) {
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	_, err := e.Apply(context.Background(), e.LocalPrincipal(), io.NopCloser(bytes.NewBufferString("{\"type\":\"document\",\"path\":\"x.md\"}\n")), rag.ApplyOptions{Collection: "docs"})
	if !errors.Is(err, rag.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}
