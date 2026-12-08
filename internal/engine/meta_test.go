package engine_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/szymonrychu/any-rag/internal/rag"
)

func TestIngestAppliesMetaAlsoForUnchangedContent(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	p := e.LocalPrincipal()
	a := rag.DocRef{Collection: "docs", Path: "a.md"}
	ingest := func(f rag.IngestFile) error {
		_, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{f}})
		return err
	}
	content := []byte("# A\n\nalpha\n")
	if err := ingest(rag.IngestFile{Path: "a.md", Content: content, Meta: map[string]string{"source": "s1"}}); err != nil {
		t.Fatal(err)
	}
	if err := ingest(rag.IngestFile{Path: "a.md", Content: content, Meta: map[string]string{"source": "s2", "x": "1"}, InternalMeta: map[string]string{"uid": "7"}}); err != nil {
		t.Fatal(err)
	}
	d, err := e.GetDocument(ctx, p, a)
	if err != nil || d.Version != 1 || !maps.Equal(d.Meta, map[string]string{"source": "s2", "x": "1"}) || !maps.Equal(d.InternalMeta, map[string]string{"uid": "7"}) {
		t.Fatalf("document = version %d meta %v internal %v, %v", d.Version, d.Meta, d.InternalMeta, err)
	}
	bad := rag.IngestFile{Path: "b.md", Content: []byte("# B\n"), Meta: map[string]string{"Bad Key": "v"}}
	if err := ingest(bad); !errors.Is(err, rag.ErrInvalid) {
		t.Fatalf("bad meta key: err = %v, want ErrInvalid", err)
	}
	if _, err := e.GetDocument(ctx, p, rag.DocRef{Collection: "docs", Path: "b.md"}); !errors.Is(err, rag.ErrNotFound) {
		t.Fatalf("b.md written despite invalid meta: %v", err)
	}
}

func TestSetMetaAndFindByMeta(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	p := e.LocalPrincipal()
	var files []rag.IngestFile
	for i := range 5 {
		files = append(files, rag.IngestFile{Path: fmt.Sprintf("n%d.md", i), Content: []byte("# N\n"), InternalMeta: map[string]string{"uid": "u"}})
	}
	if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: files}); err != nil {
		t.Fatal(err)
	}
	d, err := e.SetMeta(ctx, p, rag.MetaChange{Ref: rag.DocRef{Collection: "docs", Path: "n0.md"}, Set: map[string]string{"k": "v"}, Unset: []string{"missing"}})
	if err != nil || d.Meta["k"] != "v" || d.InternalMeta["uid"] != "u" {
		t.Fatalf("SetMeta = %+v, %v", d, err)
	}

	var paths []string
	cursor := ""
	for pages := 1; ; pages++ {
		page, err := e.FindByMeta(ctx, p, rag.MetaQuery{Internal: true, Key: "uid", Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range page.Documents {
			paths = append(paths, d.Path)
		}
		if cursor = page.NextCursor; cursor == "" {
			if pages != 3 {
				t.Errorf("%d pages, want 3", pages)
			}
			break
		}
	}
	if want := []string{"n0.md", "n1.md", "n2.md", "n3.md", "n4.md"}; !slices.Equal(paths, want) {
		t.Errorf("paged %v, want %v", paths, want)
	}
	v := "v"
	page, err := e.FindByMeta(ctx, p, rag.MetaQuery{Key: "k", Value: &v})
	if err != nil || len(page.Documents) != 1 || page.Documents[0].Path != "n0.md" || page.NextCursor != "" {
		t.Errorf("by value = %+v, %v", page, err)
	}
	if _, err := e.FindByMeta(ctx, p, rag.MetaQuery{Key: "uid", Cursor: "nocolon"}); !errors.Is(err, rag.ErrInvalid) {
		t.Errorf("bad cursor: %v, want ErrInvalid", err)
	}
}
