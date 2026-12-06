package engine_test

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/szymonrychu/any-rag/internal/backup"
	"github.com/szymonrychu/any-rag/internal/migrations"
	"github.com/szymonrychu/any-rag/internal/rag"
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
