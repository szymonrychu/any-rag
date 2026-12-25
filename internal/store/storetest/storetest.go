// Package storetest is the conformance suite every store.Store implementation
// runs. Part 1 covers CRUD, tenant isolation, the change feed and concurrent
// writers; later parts add vectors, ACL filtering and the queue.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/szymonrychu/any-rag/internal/access"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// Opener returns a fresh, empty, migrated store and closes it at test end.
type Opener func(t *testing.T) store.Store

var testSpace = embed.Space{Provider: "stub", Model: "m", Dims: 3, Normalised: true}

func principal(tenant rag.TenantID) rag.Principal {
	return rag.Principal{Subject: "u", TenantID: tenant, Admin: true}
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

func reader(tenant rag.TenantID, groups ...string) rag.Principal {
	return rag.Principal{Subject: "r", TenantID: tenant, Groups: groups}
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
		if _, err := f.s.CreateCollection(ctx, f.a, rag.CollectionSpec{Name: "a"}, f.space); !errors.Is(err, rag.ErrExists) {
			t.Errorf("duplicate create error = %v, want ErrExists", err)
		}
		if err := f.s.DeleteCollection(ctx, f.a, "a"); err != nil {
			t.Fatal(err)
		}
		if err := f.s.DeleteCollection(ctx, f.a, "a"); !errors.Is(err, rag.ErrNotFound) {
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
		if _, err := f.s.GetChunk(ctx, f.a, "c1"); !errors.Is(err, rag.ErrNotFound) {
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
		if err != nil || !reflect.DeepEqual(c, want) {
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
		if _, err := f.s.GetDocument(ctx, f.a, rag.DocRef{Collection: "docs", Path: "missing.md"}); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("missing document error = %v", err)
		}
		if _, err := f.s.PutDocument(ctx, f.a, write(rag.DocRef{Collection: "nope", Path: "a.md"}, "h")); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("put into missing collection error = %v", err)
		}
	})

	t.Run("ListChunksReturnsOneReadableDocumentInOrder", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		f.collection(t, f.b, "docs")
		for _, w := range []struct {
			p rag.Principal
			w store.DocumentWrite
		}{
			{f.a, write(ref, "h1", chunk("c2", 1, "two"), chunk("c1", 0, "one"))},
			{f.a, write(rag.DocRef{Collection: "docs", Path: "b.md"}, "h2", chunk("c3", 0, "other document"))},
			{f.b, write(ref, "h3", chunk("c4", 0, "other tenant"))},
		} {
			if _, err := f.s.PutDocument(ctx, w.p, w.w); err != nil {
				t.Fatal(err)
			}
		}
		for name, c := range map[string]struct {
			p    rag.Principal
			want []rag.ChunkID
		}{
			"admin":    {f.a, []rag.ChunkID{"c1", "c2"}},
			"reader":   {reader("default", "r1"), []rag.ChunkID{"c1", "c2"}},
			"stranger": {reader("default", "nobody"), nil},
		} {
			chunks, err := f.s.ListChunks(ctx, c.p, ref)
			var got []rag.ChunkID
			for _, ch := range chunks {
				got = append(got, ch.ID)
			}
			if err != nil || !slices.Equal(got, c.want) {
				t.Errorf("%s: chunks = %v, %v; want %v", name, got, err, c.want)
			}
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
		if err := f.s.DeleteDocument(ctx, f.a, ref); !errors.Is(err, rag.ErrNotFound) {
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
		all, err := f.s.Changes(ctx, f.a, "docs", 0, 0, false)
		if err != nil || len(all) != 3 {
			t.Fatalf("changes = %+v, %v", all, err)
		}
		for i, wantOp := range []rag.ChangeOp{rag.ChangeUpsert, rag.ChangeUpsert, rag.ChangeDelete} {
			if all[i].Op != wantOp || all[i].Version != int64(i+1) || all[i].Collection != "docs" || (i > 0 && all[i].Seq <= all[i-1].Seq) {
				t.Errorf("change %d = %+v", i, all[i])
			}
		}
		page, _ := f.s.Changes(ctx, f.a, "docs", all[0].Seq, 1, false)
		if len(page) != 1 || page[0].Seq != all[1].Seq {
			t.Errorf("page after first with limit 1 = %+v", page)
		}
		if _, err := f.s.Changes(ctx, f.a, "missing", 0, 0, false); !errors.Is(err, rag.ErrNotFound) {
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
			if !errors.Is(err, rag.ErrNotFound) {
				t.Errorf("%s as other tenant: %v, want ErrNotFound", name, err)
			}
		}
		chunks, _ := f.s.ListChunks(ctx, f.b, ref)
		feed, _ := f.s.Changes(ctx, f.b, "docs", 0, 0, false)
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

	t.Run("TenantsStayIsolatedForNonAdminsWithTheSameGroups", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		f.collection(t, f.b, "docs")
		if _, err := f.s.PutDocument(ctx, f.a, write(ref, "h1", chunk("c1", 0, "secret"))); err != nil {
			t.Fatal(err)
		}
		other := reader(f.b.TenantID, "r1", "r2", "w1")
		if _, err := f.s.GetDocument(ctx, other, ref); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("GetDocument with matching groups in another tenant: %v", err)
		}
		if _, err := f.s.GetChunk(ctx, other, "c1"); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("GetChunk with matching groups in another tenant: %v", err)
		}
		if err := f.s.DeleteDocument(ctx, other, ref); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("DeleteDocument with matching groups in another tenant: %v", err)
		}
		if feed, _ := f.s.Changes(ctx, other, "docs", 0, 0, false); len(feed) != 0 {
			t.Errorf("feed leaked %d entries", len(feed))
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
		if _, err := f.s.GetDocument(ctx, f.a, ref); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("document after failed write: %v, want ErrNotFound", err)
		}
		if feed, err := f.s.Changes(ctx, f.a, "docs", 0, 0, false); err != nil || len(feed) != 0 {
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
		feed, err := f.s.Changes(ctx, f.a, "docs", 0, 0, false)
		if err != nil || len(feed) != writers {
			t.Fatalf("changes = %d, %v, want %d", len(feed), err, writers)
		}
		for i := 1; i < len(feed); i++ {
			if feed[i].Seq <= feed[i-1].Seq {
				t.Errorf("feed not strictly increasing: %+v", feed)
			}
		}
	})

	t.Run("GetChunksAndChunksAroundScopedByTenantAndGroup", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		f.collection(t, f.b, "docs")
		put := func(p rag.Principal, groups ...string) rag.DocumentID {
			w := write(ref, "h1", chunk("c0", 0, "zero"), chunk("c1", 1, "one"), chunk("c2", 2, "two"), chunk("c3", 3, "three"))
			if groups != nil {
				w.ReadGroups = groups
			}
			d, err := f.s.PutDocument(ctx, p, w)
			if err != nil {
				t.Fatal(err)
			}
			return d.ID
		}
		doc := put(f.a)
		texts := func(cs []rag.Chunk) (out []string) {
			for _, c := range cs {
				out = append(out, c.Text)
			}
			return out
		}
		for _, c := range []struct {
			ordinal, n int
			want       []string
		}{{1, 1, []string{"zero", "two"}}, {0, 2, []string{"one", "two"}}, {3, 1, []string{"two"}}, {1, 9, []string{"zero", "two", "three"}}} {
			if got, err := f.s.ChunksAround(ctx, f.a, doc, c.ordinal, c.n); err != nil || !slices.Equal(texts(got), c.want) {
				t.Errorf("ChunksAround(%d, %d) = %v, %v; want %v", c.ordinal, c.n, texts(got), err, c.want)
			}
		}
		got, err := f.s.GetChunks(ctx, f.a, []rag.ChunkID{"c1", "c3", "missing"})
		if err != nil || len(got) != 2 || got["c1"].Text != "one" || got["c3"].Text != "three" {
			t.Errorf("GetChunks = %+v, %v", got, err)
		}
		// Another tenant and a group without read access see nothing.
		if got, _ := f.s.ChunksAround(ctx, f.b, doc, 1, 1); len(got) != 0 {
			t.Errorf("ChunksAround across tenants = %+v", got)
		}
		if got, _ := f.s.GetChunks(ctx, f.b, []rag.ChunkID{"c1"}); len(got) != 0 {
			t.Errorf("GetChunks across tenants = %+v", got)
		}
		none := reader("default", "nope")
		if got, _ := f.s.ChunksAround(ctx, none, doc, 1, 1); len(got) != 0 {
			t.Errorf("ChunksAround without read group = %+v", got)
		}
		if got, _ := f.s.GetChunks(ctx, none, []rag.ChunkID{"c1"}); len(got) != 0 {
			t.Errorf("GetChunks without read group = %+v", got)
		}
	})

	t.Run("ReadGroupsFilterEveryReadPathAndAdminsBypass", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		refB := rag.DocRef{Collection: "docs", Path: "b.md"}
		if _, err := f.s.PutDocument(ctx, f.a, write(ref, "h1", chunk("ca", 0, "a"))); err != nil { // read r1, r2
			t.Fatal(err)
		}
		wb := write(refB, "h2", chunk("cb", 0, "b"))
		wb.ReadGroups = []string{"r2"}
		if _, err := f.s.PutDocument(ctx, f.a, wb); err != nil {
			t.Fatal(err)
		}
		r1, none := reader("default", "r1"), reader("default")
		if _, err := f.s.GetDocument(ctx, r1, ref); err != nil {
			t.Errorf("r1 reads a.md: %v", err)
		}
		for name, err := range map[string]error{
			"GetDocument no groups": func() error { _, err := f.s.GetDocument(ctx, none, ref); return err }(),
			"GetDocument wrong grp": func() error { _, err := f.s.GetDocument(ctx, r1, refB); return err }(),
			"GetChunk wrong group":  func() error { _, err := f.s.GetChunk(ctx, r1, "cb"); return err }(),
		} {
			if !errors.Is(err, rag.ErrNotFound) {
				t.Errorf("%s: %v, want ErrNotFound", name, err)
			}
		}
		if c, err := f.s.GetChunk(ctx, r1, "ca"); err != nil || c.Text != "a" {
			t.Errorf("GetChunk readable = %+v, %v", c, err)
		}
		if got, _ := f.s.ListChunks(ctx, r1, refB); len(got) != 0 {
			t.Errorf("ListChunks of unreadable doc = %+v", got)
		}
		if err := f.s.DeleteDocument(ctx, f.a, refB); err != nil {
			t.Fatal(err)
		}
		feed, _ := f.s.Changes(ctx, r1, "docs", 0, 0, false)
		all, _ := f.s.Changes(ctx, f.a, "docs", 0, 0, false)
		if len(feed) != 1 || len(all) != 3 {
			t.Errorf("feed for r1 = %d (want 1), admin = %d (want 3)", len(feed), len(all))
		}
		if got, _ := f.s.Changes(ctx, none, "docs", 0, 0, false); len(got) != 0 {
			t.Errorf("feed without groups = %+v", got)
		}
		if _, err := f.s.GetDocument(ctx, reader("other", "r1"), ref); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("same group in another tenant: %v", err)
		}
	})

	t.Run("WildcardGroupHoldersMatchEveryStampedGroup", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		if _, err := f.s.PutDocument(ctx, f.a, write(ref, "h1", chunk("c1", 0, "x"))); err != nil { // read r1,r2 write w1
			t.Fatal(err)
		}
		star, other := reader("default", rag.WildcardGroup), reader("default", "zz")
		star.AllGroups = true // trusted flag, as the local loader sets it
		if _, err := f.s.GetDocument(ctx, star, ref); err != nil {
			t.Errorf("wildcard GetDocument: %v", err)
		}
		if _, err := f.s.GetChunk(ctx, star, "c1"); err != nil {
			t.Errorf("wildcard GetChunk: %v", err)
		}
		if got, _ := f.s.ListChunks(ctx, star, ref); len(got) != 1 {
			t.Errorf("wildcard ListChunks = %+v", got)
		}
		if got, _ := f.s.Changes(ctx, star, "docs", 0, 0, false); len(got) != 1 {
			t.Errorf("wildcard Changes = %+v", got)
		}
		literal := reader("default", rag.WildcardGroup)
		if _, err := f.s.GetDocument(ctx, literal, ref); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("a literal * group without AllGroups reads: %v", err)
		}
		if _, err := f.s.GetChunk(ctx, literal, "c1"); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("a literal * group without AllGroups reads a chunk: %v", err)
		}
		if got, _ := f.s.ListChunks(ctx, literal, ref); len(got) != 0 {
			t.Errorf("a literal * group without AllGroups lists chunks %+v", got)
		}
		if got, _ := f.s.Changes(ctx, literal, "docs", 0, 0, false); len(got) != 0 {
			t.Errorf("a literal * group without AllGroups sees changes %+v", got)
		}
		if _, err := f.s.PutDocument(ctx, literal, write(ref, "h3")); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("a literal * group without AllGroups writes: %v", err)
		}
		if _, err := f.s.GetDocument(ctx, rag.Principal{TenantID: "other", Groups: []string{rag.WildcardGroup}, AllGroups: true}, ref); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("wildcard in another tenant: %v", err)
		}
		if _, err := f.s.PutDocument(ctx, star, write(ref, "h2")); err != nil {
			t.Errorf("wildcard overwrite: %v", err)
		}
		if _, err := f.s.GetDocument(ctx, other, ref); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("non-wildcard reads another group: %v", err)
		}
		if err := f.s.DeleteDocument(ctx, star, ref); err != nil {
			t.Errorf("wildcard delete: %v", err)
		}
	})

	t.Run("WritesNeedAStampedWriteGroup", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		if _, err := f.s.PutDocument(ctx, f.a, write(ref, "h1", chunk("c1", 0, "x"))); err != nil { // read r1,r2 write w1
			t.Fatal(err)
		}
		hidden, readOnly, writer := reader("default", "zz"), reader("default", "r1"), reader("default", "w1", "r1")
		if err := f.s.DeleteDocument(ctx, hidden, ref); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("delete without read access: %v, want ErrNotFound", err)
		}
		if err := f.s.DeleteDocument(ctx, readOnly, ref); !errors.Is(err, rag.ErrForbidden) {
			t.Errorf("delete by reader: %v, want ErrForbidden", err)
		}
		if _, err := f.s.PutDocument(ctx, readOnly, write(ref, "h2")); !errors.Is(err, rag.ErrForbidden) {
			t.Errorf("overwrite by reader: %v, want ErrForbidden", err)
		}
		if _, err := f.s.PutDocument(ctx, writer, write(ref, "h2")); err != nil {
			t.Errorf("overwrite by writer: %v", err)
		}
		if err := f.s.DeleteDocument(ctx, writer, ref); err != nil {
			t.Errorf("delete by writer: %v", err)
		}
	})

	t.Run("RestampReplacesGroupsOfStaleDocumentsOnly", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		f.collection(t, f.b, "docs")
		stale := write(ref, "h1", chunk("c1", 0, "x"))
		stale.ACLRuleID, stale.ACLConfigHash = "rule-1", "old"
		fresh := write(rag.DocRef{Collection: "docs", Path: "f.md"}, "h2", chunk("c2", 0, "y"))
		fresh.ACLRuleID, fresh.ACLConfigHash = "rule-1", "new"
		for _, w := range []store.DocumentWrite{stale, fresh} {
			if _, err := f.s.PutDocument(ctx, f.a, w); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.s.PutDocument(ctx, f.b, stale); err != nil {
			t.Fatal(err)
		}
		if ok, err := f.s.StaleACL(ctx, f.a, "new"); err != nil || !ok {
			t.Fatalf("StaleACL = %v, %v", ok, err)
		}
		var seen []string
		n, err := f.s.RestampACL(ctx, f.a, "new", func(r rag.DocRef) access.Stamp {
			seen = append(seen, r.Path)
			return access.Stamp{RuleID: "rule-2", Read: []string{"newr"}, Write: []string{"neww"}}
		})
		if err != nil || n != 1 || len(seen) != 1 || seen[0] != "a.md" {
			t.Fatalf("restamped %d (%v), %v", n, seen, err)
		}
		if _, err := f.s.GetDocument(ctx, reader("default", "r1"), ref); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("old reader after restamp: %v", err)
		}
		got, err := f.s.GetDocument(ctx, reader("default", "newr"), ref)
		if err != nil || !slices.Equal(got.WriteGroups, []string{"neww"}) || got.Version != 1 {
			t.Errorf("new reader = %+v, %v", got, err)
		}
		if ok, _ := f.s.StaleACL(ctx, f.a, "new"); ok {
			t.Error("still stale after restamp")
		}
		if ok, _ := f.s.StaleACL(ctx, f.b, "new"); !ok {
			t.Error("other tenant's stamps were touched")
		}
	})

	t.Run("ConfigChangeRestampsDocuments", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		oldRules, err := access.New(config.Access{Rules: []config.AccessRule{
			{Collection: "*", Path: "**", Read: []string{"staff"}, Write: []string{"staff"}}}})
		if err != nil {
			t.Fatal(err)
		}
		newRules, err := access.New(config.Access{Rules: []config.AccessRule{
			{Collection: "*", Path: "public/**", Read: []string{"staff", "guest"}, Write: []string{"staff"}},
			{Collection: "*", Path: "**", Read: []string{"staff"}, Write: []string{"staff"}}}})
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"public/a.md", "private/b.md"} {
			dref := rag.DocRef{Collection: "docs", Path: path}
			st, _ := oldRules.Match(dref)
			w := write(dref, "h-"+path, chunk("c-"+path, 0, "x"))
			w.ACLRuleID, w.ACLConfigHash, w.ReadGroups, w.WriteGroups = st.RuleID, oldRules.Hash(), st.Read, st.Write
			if _, err := f.s.PutDocument(ctx, f.a, w); err != nil {
				t.Fatal(err)
			}
		}
		guest := reader(f.a.TenantID, "guest")
		pub, priv := rag.DocRef{Collection: "docs", Path: "public/a.md"}, rag.DocRef{Collection: "docs", Path: "private/b.md"}
		if _, err := f.s.GetDocument(ctx, guest, pub); !errors.Is(err, rag.ErrNotFound) {
			t.Fatalf("guest before restamp: %v", err)
		}
		if ok, err := f.s.StaleACL(ctx, f.a, newRules.Hash()); err != nil || !ok {
			t.Fatalf("StaleACL under new rules = %v, %v", ok, err)
		}
		if ok, err := f.s.StaleACL(ctx, f.a, oldRules.Hash()); err != nil || ok {
			t.Fatalf("StaleACL under old rules = %v, %v", ok, err)
		}
		n, err := f.s.RestampACL(ctx, f.a, newRules.Hash(), func(r rag.DocRef) access.Stamp {
			st, _ := newRules.Match(r)
			return st
		})
		if err != nil || n != 2 {
			t.Fatalf("restamped %d, %v", n, err)
		}
		if _, err := f.s.GetDocument(ctx, guest, pub); err != nil {
			t.Errorf("guest after restamp, public: %v", err)
		}
		if _, err := f.s.GetDocument(ctx, guest, priv); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("guest after restamp, private: %v", err)
		}
		if ok, _ := f.s.StaleACL(ctx, f.a, newRules.Hash()); ok {
			t.Error("still stale after restamp")
		}
	})

	runGraph(t, open)
	runMeta(t, open)
}
