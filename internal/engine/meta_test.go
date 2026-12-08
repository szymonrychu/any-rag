package engine_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
)

var metaDocA = rag.DocRef{Collection: "docs", Path: "a.md"}

func openMeta(t *testing.T) (*engine.Engine, rag.Principal) {
	t.Helper()
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	return e, e.LocalPrincipal()
}

func ingestOne(e *engine.Engine, p rag.Principal, f rag.IngestFile) error {
	_, err := e.Ingest(context.Background(), p, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{f}})
	return err
}

func TestIngestAppliesMetaForUnchangedContent(t *testing.T) {
	ctx := context.Background()
	e, p := openMeta(t)
	content := []byte("# A\n\nalpha\n")
	if err := ingestOne(e, p, rag.IngestFile{Path: "a.md", Content: content, Meta: map[string]string{"source": "s1"}}); err != nil {
		t.Fatal(err)
	}
	if err := ingestOne(e, p, rag.IngestFile{Path: "a.md", Content: content, Meta: map[string]string{"source": "s2", "x": "1"}, InternalMeta: map[string]string{"uid": "7"}}); err != nil {
		t.Fatal(err)
	}
	d, err := e.GetDocument(ctx, p, metaDocA)
	if err != nil || d.Version != 1 || !maps.Equal(d.Meta, map[string]string{"source": "s2", "x": "1"}) || !maps.Equal(d.InternalMeta, map[string]string{"uid": "7"}) {
		t.Fatalf("document = version %d meta %v internal %v, %v", d.Version, d.Meta, d.InternalMeta, err)
	}
}

func TestIngestRejectsInvalidMetaWithoutWriting(t *testing.T) {
	e, p := openMeta(t)
	err := ingestOne(e, p, rag.IngestFile{Path: "b.md", Content: []byte("# B\n"), Meta: map[string]string{"Bad Key": "v"}})
	if !errors.Is(err, rag.ErrInvalid) {
		t.Fatalf("bad meta key: err = %v, want ErrInvalid", err)
	}
	if _, err := e.GetDocument(context.Background(), p, rag.DocRef{Collection: "docs", Path: "b.md"}); !errors.Is(err, rag.ErrNotFound) {
		t.Fatalf("b.md written despite invalid meta: %v", err)
	}
}

func TestIngestRejectsMetaOverKeyCapWithoutWritingContent(t *testing.T) {
	ctx := context.Background()
	e, p := openMeta(t)
	full := map[string]string{}
	for i := range rag.MetaMaxKeys {
		full[fmt.Sprintf("k%d", i)] = "v"
	}
	if err := ingestOne(e, p, rag.IngestFile{Path: "a.md", Content: []byte("# A\n\none\n"), Meta: full}); err != nil {
		t.Fatal(err)
	}
	err := ingestOne(e, p, rag.IngestFile{Path: "a.md", Content: []byte("# A\n\ntwo\n"), Meta: map[string]string{"extra": "v"}})
	if !errors.Is(err, rag.ErrInvalid) {
		t.Fatalf("over cap: err = %v, want ErrInvalid", err)
	}
	d, err := e.GetDocument(ctx, p, metaDocA)
	if err != nil || d.Version != 1 {
		t.Fatalf("content written before the cap failed: version %d, %v", d.Version, err)
	}
}

func TestSetMetaSetsAndUnsetsKeepingInternal(t *testing.T) {
	e, p := openMeta(t)
	if err := ingestOne(e, p, rag.IngestFile{Path: "a.md", Content: []byte("# N\n"), Meta: map[string]string{"gone": "1"}, InternalMeta: map[string]string{"uid": "u"}}); err != nil {
		t.Fatal(err)
	}
	d, err := e.SetMeta(context.Background(), p, rag.MetaChange{Ref: metaDocA, Set: map[string]string{"k": "v"}, Unset: []string{"gone", "missing"}})
	if err != nil || !maps.Equal(d.Meta, map[string]string{"k": "v"}) || d.InternalMeta["uid"] != "u" {
		t.Fatalf("SetMeta = %+v, %v", d, err)
	}
}

func ingestFive(t *testing.T, e *engine.Engine, p rag.Principal) {
	t.Helper()
	var files []rag.IngestFile
	for i := range 5 {
		files = append(files, rag.IngestFile{Path: fmt.Sprintf("n%d.md", i), Content: []byte("# N\n"), InternalMeta: map[string]string{"uid": "u"}})
	}
	if _, err := e.Ingest(context.Background(), p, rag.IngestRequest{Collection: "docs", Files: files}); err != nil {
		t.Fatal(err)
	}
}

func TestFindByMetaPagesInPathOrder(t *testing.T) {
	ctx := context.Background()
	e, p := openMeta(t)
	ingestFive(t, e, p)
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
}

func TestFindByMetaFiltersByValue(t *testing.T) {
	e, p := openMeta(t)
	ingestFive(t, e, p)
	if _, err := e.SetMeta(context.Background(), p, rag.MetaChange{Ref: rag.DocRef{Collection: "docs", Path: "n0.md"}, Set: map[string]string{"k": "v"}}); err != nil {
		t.Fatal(err)
	}
	v := "v"
	page, err := e.FindByMeta(context.Background(), p, rag.MetaQuery{Key: "k", Value: &v})
	if err != nil || len(page.Documents) != 1 || page.Documents[0].Path != "n0.md" || page.NextCursor != "" {
		t.Errorf("by value = %+v, %v", page, err)
	}
}

func TestFindByMetaRejectsBadCursor(t *testing.T) {
	e, p := openMeta(t)
	if _, err := e.FindByMeta(context.Background(), p, rag.MetaQuery{Key: "uid", Cursor: "nocolon"}); !errors.Is(err, rag.ErrInvalid) {
		t.Errorf("bad cursor: %v, want ErrInvalid", err)
	}
}
