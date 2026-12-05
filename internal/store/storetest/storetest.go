// Package storetest is the conformance suite every store.Store implementation
// runs. Part 1 covers CRUD, tenant isolation, the change feed and concurrent
// writers; later parts add vectors, ACL filtering and the queue.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// Opener returns a fresh, empty, migrated store and closes it at test end.
type Opener func(t *testing.T) store.Store

var testSpace = embed.Space{Provider: "stub", Model: "m", Dims: 3, Normalised: true}

func principal(tenant rag.TenantID) rag.Principal {
	return rag.Principal{Subject: "u", TenantID: tenant}
}

// fixture is a store with two tenants and a registered space.
type fixture struct {
	s     store.Store
	space rag.SpaceID
	a, b  rag.Principal
}

func setup(t *testing.T, open Opener) fixture {
	t.Helper()
	ctx := context.Background()
	s := open(t)
	f := fixture{s: s, a: principal("default"), b: principal("other")}
	if err := s.EnsureTenant(ctx, f.b.TenantID); err != nil {
		t.Fatal(err)
	}
	var err error
	if f.space, err = s.RegisterSpace(ctx, testSpace, 256); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) collection(t *testing.T, p rag.Principal, name string) {
	t.Helper()
	if _, err := f.s.CreateCollection(context.Background(), p, rag.CollectionSpec{Name: name}, f.space); err != nil {
		t.Fatal(err)
	}
}

func chunk(id string, ordinal int, text string) rag.Chunk {
	return rag.Chunk{ID: rag.ChunkID(id), Ordinal: ordinal, Kind: rag.KindParagraph, ChunkHash: "h" + id,
		HeadingPath: "A > B", Text: text, StartLine: 1, EndLine: 2, StartByte: 0, EndByte: len(text), Lang: "en"}
}

func write(ref rag.DocRef, hash string, chunks ...rag.Chunk) store.DocumentWrite {
	return store.DocumentWrite{Ref: ref, ContentHash: hash, OriginInstanceID: "origin", SizeBytes: 10,
		FrontMatter: map[string]any{"title": "T"}, ReadGroups: []string{"r1", "r2"}, WriteGroups: []string{"w1"}, Chunks: chunks}
}

// Run executes the part 1 conformance suite.
func Run(t *testing.T, open Opener) {
	ctx := context.Background()
	ref := rag.DocRef{Collection: "docs", Path: "a.md"}

	t.Run("InstanceIDIsStable", func(t *testing.T) {
		s := open(t)
		first, err := s.InstanceID(ctx)
		if err != nil || first == "" {
			t.Fatalf("InstanceID = %q, %v", first, err)
		}
		if again, _ := s.InstanceID(ctx); again != first {
			t.Errorf("instance id changed: %q then %q", first, again)
		}
	})

	t.Run("RegisterSpaceIsIdempotentPerSpaceKey", func(t *testing.T) {
		s := open(t)
		first, err := s.RegisterSpace(ctx, testSpace, 256)
		if err != nil {
			t.Fatal(err)
		}
		again, _ := s.RegisterSpace(ctx, testSpace, 256)
		other := testSpace
		other.Model = "m2"
		different, _ := s.RegisterSpace(ctx, other, 256)
		if again != first || different == first {
			t.Errorf("ids first=%d again=%d different=%d", first, again, different)
		}
	})

	t.Run("CollectionsCreateListDelete", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "b")
		f.collection(t, f.a, "a")
		got, err := f.s.ListCollections(ctx, f.a)
		if err != nil || len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" || got[0].SpaceID != f.space || got[0].FTSLanguage != "simple" {
			t.Fatalf("list = %+v, %v", got, err)
		}
		if _, err := f.s.CreateCollection(ctx, f.a, rag.CollectionSpec{Name: "a"}, f.space); !errors.Is(err, store.ErrExists) {
			t.Errorf("duplicate create error = %v, want ErrExists", err)
		}
		if err := f.s.DeleteCollection(ctx, f.a, "a"); err != nil {
			t.Fatal(err)
		}
		if err := f.s.DeleteCollection(ctx, f.a, "a"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("second delete error = %v, want ErrNotFound", err)
		}
		if got, _ := f.s.ListCollections(ctx, f.a); len(got) != 1 {
			t.Errorf("collections after delete = %+v", got)
		}
	})

	t.Run("DeleteCollectionRemovesItsDocuments", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		if _, err := f.s.PutDocument(ctx, f.a, write(ref, "h1", chunk("c1", 0, "x"))); err != nil {
			t.Fatal(err)
		}
		if err := f.s.DeleteCollection(ctx, f.a, "docs"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.GetChunk(ctx, f.a, "c1"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("chunk after collection delete: %v", err)
		}
	})

	t.Run("DocumentRoundTripAndVersioning", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		v1, err := f.s.PutDocument(ctx, f.a, write(ref, "h1", chunk("c1", 0, "one"), chunk("c2", 1, "two")))
		if err != nil {
			t.Fatal(err)
		}
		got, err := f.s.GetDocument(ctx, f.a, ref)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != v1.ID || got.Version != 1 || got.ContentHash != "h1" || got.Status != rag.DocPending || got.OriginInstanceID != "origin" ||
			got.FrontMatter["title"] != "T" || !slices.Equal(got.ReadGroups, []string{"r1", "r2"}) || !slices.Equal(got.WriteGroups, []string{"w1"}) {
			t.Errorf("document = %+v", got)
		}
		c, err := f.s.GetChunk(ctx, f.a, "c2")
		want := chunk("c2", 1, "two")
		want.DocumentID = got.ID
		if err != nil || c != want {
			t.Errorf("chunk = %+v, %v; want %+v", c, err, want)
		}
		w2 := write(ref, "h2", chunk("c3", 0, "three"))
		w2.ParentHash, w2.ReadGroups = "h1", []string{"r9"}
		v2, err := f.s.PutDocument(ctx, f.a, w2)
		if err != nil {
			t.Fatal(err)
		}
		chunks, _ := f.s.ListChunks(ctx, f.a, ref)
		if v2.ID != v1.ID || v2.Version != 2 || v2.ParentHash != "h1" || !slices.Equal(v2.ReadGroups, []string{"r9"}) || len(chunks) != 1 || chunks[0].ID != "c3" {
			t.Errorf("v2 = %+v chunks = %+v", v2, chunks)
		}
		if _, err := f.s.GetDocument(ctx, f.a, rag.DocRef{Collection: "docs", Path: "missing.md"}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("missing document error = %v", err)
		}
		if _, err := f.s.PutDocument(ctx, f.a, write(rag.DocRef{Collection: "nope", Path: "a.md"}, "h")); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("put into missing collection error = %v", err)
		}
	})

	t.Run("DeleteDocumentLeavesTombstoneThatARewriteRevives", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		if _, err := f.s.PutDocument(ctx, f.a, write(ref, "h1", chunk("c1", 0, "x"))); err != nil {
			t.Fatal(err)
		}
		if err := f.s.DeleteDocument(ctx, f.a, ref); err != nil {
			t.Fatal(err)
		}
		got, err := f.s.GetDocument(ctx, f.a, ref)
		chunks, _ := f.s.ListChunks(ctx, f.a, ref)
		if err != nil || !got.Deleted || got.Version != 2 || len(chunks) != 0 {
			t.Errorf("tombstone = %+v, %v, chunks %d", got, err, len(chunks))
		}
		if err := f.s.DeleteDocument(ctx, f.a, ref); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("delete of tombstone error = %v", err)
		}
		if revived, err := f.s.PutDocument(ctx, f.a, write(ref, "h3", chunk("c9", 0, "y"))); err != nil || revived.Deleted || revived.Version != 3 {
			t.Errorf("revived = %+v, %v", revived, err)
		}
	})

	t.Run("ChangeFeedIsOrderedPagedAndSurvivesCollectionDelete", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		f.collection(t, f.a, "other")
		for i, hash := range []string{"h1", "h2"} {
			if _, err := f.s.PutDocument(ctx, f.a, write(ref, hash, chunk(fmt.Sprintf("c%d", i), 0, "x"))); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.s.PutDocument(ctx, f.a, write(rag.DocRef{Collection: "other", Path: "z.md"}, "hz")); err != nil {
			t.Fatal(err)
		}
		if err := f.s.DeleteDocument(ctx, f.a, ref); err != nil {
			t.Fatal(err)
		}
		all, err := f.s.Changes(ctx, f.a, "docs", 0, 0)
		if err != nil || len(all) != 3 {
			t.Fatalf("changes = %+v, %v", all, err)
		}
		for i, wantOp := range []rag.ChangeOp{rag.ChangeUpsert, rag.ChangeUpsert, rag.ChangeDelete} {
			if all[i].Op != wantOp || all[i].Version != int64(i+1) || all[i].Collection != "docs" || (i > 0 && all[i].Seq <= all[i-1].Seq) {
				t.Errorf("change %d = %+v", i, all[i])
			}
		}
		page, _ := f.s.Changes(ctx, f.a, "docs", all[0].Seq, 1)
		if len(page) != 1 || page[0].Seq != all[1].Seq {
			t.Errorf("page after first with limit 1 = %+v", page)
		}
		if _, err := f.s.Changes(ctx, f.a, "missing", 0, 0); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("feed of missing collection error = %v", err)
		}
	})

	t.Run("TenantsCannotSeeEachOthersData", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		f.collection(t, f.b, "docs") // the same name in another tenant is allowed
		if _, err := f.s.PutDocument(ctx, f.a, write(ref, "h1", chunk("c1", 0, "secret"))); err != nil {
			t.Fatal(err)
		}
		checks := map[string]error{}
		_, checks["GetDocument"] = f.s.GetDocument(ctx, f.b, ref)
		_, checks["GetChunk"] = f.s.GetChunk(ctx, f.b, "c1")
		checks["DeleteDocument"] = f.s.DeleteDocument(ctx, f.b, ref)
		for name, err := range checks {
			if !errors.Is(err, store.ErrNotFound) {
				t.Errorf("%s as other tenant: %v, want ErrNotFound", name, err)
			}
		}
		chunks, _ := f.s.ListChunks(ctx, f.b, ref)
		feed, _ := f.s.Changes(ctx, f.b, "docs", 0, 0)
		if len(chunks) != 0 || len(feed) != 0 {
			t.Errorf("other tenant sees chunks %d, changes %d", len(chunks), len(feed))
		}
		if cols, _ := f.s.ListCollections(ctx, f.b); len(cols) != 1 {
			t.Errorf("other tenant collections = %+v", cols)
		}
		if err := f.s.DeleteCollection(ctx, f.b, "docs"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.GetDocument(ctx, f.a, ref); err != nil {
			t.Errorf("tenant a lost its document when b deleted its collection: %v", err)
		}
	})

	t.Run("TenantsMayUseTheSameChunkID", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		f.collection(t, f.b, "docs")
		for _, c := range []struct {
			p    rag.Principal
			text string
		}{{f.a, "from a"}, {f.b, "from b"}} {
			p, text := c.p, c.text
			if _, err := f.s.PutDocument(ctx, p, write(ref, "h1", chunk("same", 0, text))); err != nil {
				t.Fatalf("tenant %s: %v", p.TenantID, err)
			}
			got, err := f.s.GetChunk(ctx, p, "same")
			if err != nil || got.Text != text {
				t.Errorf("tenant %s chunk = %q, %v; want %q", p.TenantID, got.Text, err, text)
			}
		}
	})

	t.Run("PutDocumentAndItsChangeRowCommitOrRollBackTogether", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		bad := chunk("c2", 1, "bad")
		bad.Kind = "bogus"
		if _, err := f.s.PutDocument(ctx, f.a, write(ref, "h1", chunk("c1", 0, "ok"), bad)); err == nil {
			t.Fatal("PutDocument with an invalid chunk succeeded")
		}
		if _, err := f.s.GetDocument(ctx, f.a, ref); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("document after failed write: %v, want ErrNotFound", err)
		}
		if feed, err := f.s.Changes(ctx, f.a, "docs", 0, 0); err != nil || len(feed) != 0 {
			t.Errorf("change rows after failed write = %d, %v; want 0", len(feed), err)
		}
	})

	t.Run("ConcurrentWritersAllCommitWithDistinctFeedEntries", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		const writers = 8
		var wg sync.WaitGroup
		for i := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := rag.DocRef{Collection: "docs", Path: fmt.Sprintf("d%d.md", i)}
				if _, err := f.s.PutDocument(ctx, f.a, write(r, "h", chunk(fmt.Sprintf("k%d", i), 0, "x"))); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		feed, err := f.s.Changes(ctx, f.a, "docs", 0, 0)
		if err != nil || len(feed) != writers {
			t.Fatalf("changes = %d, %v, want %d", len(feed), err, writers)
		}
		for i := 1; i < len(feed); i++ {
			if feed[i].Seq <= feed[i-1].Seq {
				t.Errorf("feed not strictly increasing: %+v", feed)
			}
		}
	})
}
