package storetest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

func hashes(cs []rag.Chunk) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.ChunkHash
	}
	return out
}

func (f vecFixture) missing(t *testing.T, p rag.Principal, limit int) []string {
	t.Helper()
	cs, err := f.s.MissingEmbeddings(context.Background(), p, "docs", "", limit)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.Text != c.ChunkHash {
			t.Fatalf("missing chunk %+v: want its text", c)
		}
	}
	return hashes(cs)
}

func (f vecFixture) status(t *testing.T, path string) rag.DocStatus {
	t.Helper()
	d, err := f.s.GetDocument(context.Background(), f.a, rag.DocRef{Collection: "docs", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	return d.Status
}

func (f vecFixture) pending(t *testing.T) []store.TenantCollection {
	t.Helper()
	cols, err := f.s.PendingCollections(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return cols
}

// RunEmbedding executes the embedding bookkeeping conformance suite:
// MissingEmbeddings, SetCollectionSpace, PendingCollections and DocRefs.
func RunEmbedding(t *testing.T, open Opener) {
	ctx := context.Background()
	vec := func(x float32) []float32 { v := make([]float32, vecDims); v[0] = x; return v }

	t.Run("MissingEmbeddingsListsEachUnembeddedLiveHashOnce", func(t *testing.T) {
		f := vecSetup(t, open)
		f.put(t, f.a, "docs", "a.md", "r1", "h1", "h2")
		f.put(t, f.a, "docs", "b.md", "r1", "h2", "h3")
		f.embed(t, f.a, store.Embedding{ChunkHash: "h1", Vector: vec(1)})
		if got := f.missing(t, f.a, 10); !slices.Equal(got, []string{"h2", "h3"}) {
			t.Fatalf("missing = %v, want [h2 h3]", got)
		}
		if got := f.missing(t, f.a, 1); !slices.Equal(got, []string{"h2"}) {
			t.Fatalf("missing limit 1 = %v, want [h2]", got)
		}
		if got := f.missing(t, f.b, 10); len(got) != 0 {
			t.Fatalf("other tenant missing = %v, want none", got)
		}
		if err := f.s.DeleteDocument(ctx, f.a, rag.DocRef{Collection: "docs", Path: "b.md"}); err != nil {
			t.Fatal(err)
		}
		if got := f.missing(t, f.a, 10); !slices.Equal(got, []string{"h2"}) {
			t.Fatalf("missing after delete = %v, want [h2]", got)
		}
	})

	t.Run("PutEmbeddingsReadiesOnlyDocumentsWithEveryChunkEmbeddedPerTenant", func(t *testing.T) {
		f := vecSetup(t, open)
		f.put(t, f.a, "docs", "full.md", "r1", "h1", "h2")
		f.put(t, f.a, "docs", "partial.md", "r1", "h1", "h3")
		f.put(t, f.b, "docs", "other.md", "r1", "h1", "h2")
		f.embed(t, f.a, store.Embedding{ChunkHash: "h1", Vector: vec(1)}, store.Embedding{ChunkHash: "h2", Vector: vec(2)})
		if s := f.status(t, "full.md"); s != rag.DocReady {
			t.Fatalf("every chunk embedded: status %s, want ready", s)
		}
		if s := f.status(t, "partial.md"); s != rag.DocPending {
			t.Fatalf("h3 missing: status %s, want pending", s)
		}
		// The same hashes embedded for tenant a say nothing about tenant b.
		d, err := f.s.GetDocument(ctx, f.b, rag.DocRef{Collection: "docs", Path: "other.md"})
		if err != nil || d.Status != rag.DocPending {
			t.Fatalf("other tenant: %+v, %v; want pending", d, err)
		}
		f.embed(t, f.a, store.Embedding{ChunkHash: "h3", Vector: vec(3)})
		if s := f.status(t, "partial.md"); s != rag.DocReady {
			t.Fatalf("after h3: status %s, want ready", s)
		}
		f.embed(t, f.b, store.Embedding{ChunkHash: "h1", Vector: vec(1)}, store.Embedding{ChunkHash: "h2", Vector: vec(2)})
		d, err = f.s.GetDocument(ctx, f.b, rag.DocRef{Collection: "docs", Path: "other.md"})
		if err != nil || d.Status != rag.DocReady {
			t.Fatalf("other tenant embedded: %+v, %v; want ready", d, err)
		}
	})

	t.Run("SetCollectionSpaceRebindsAndMarksDocumentsPending", func(t *testing.T) {
		f := vecSetup(t, open)
		f.put(t, f.a, "docs", "a.md", "r1", "h1")
		f.embed(t, f.a, store.Embedding{ChunkHash: "h1", Vector: vec(1)})
		if s := f.status(t, "a.md"); s != rag.DocReady || len(f.pending(t)) != 0 {
			t.Fatalf("before: status %s, pending %v; want ready, none", s, f.pending(t))
		}
		other, err := f.s.RegisterSpace(ctx, embed.Space{Provider: "stub", Model: "other", Dims: vecDims}, 256)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.s.SetCollectionSpace(ctx, f.a, "docs", other); err != nil {
			t.Fatal(err)
		}
		cols, err := f.s.ListCollections(ctx, f.a)
		if err != nil || len(cols) != 1 || cols[0].SpaceID != other {
			t.Fatalf("collections = %+v, %v; want docs in the new space", cols, err)
		}
		want := []store.TenantCollection{{TenantID: f.a.TenantID, Name: "docs"}}
		if s, p := f.status(t, "a.md"), f.pending(t); s != rag.DocPending || !slices.Equal(p, want) {
			t.Fatalf("after: status %s, pending %v; want pending, %v", s, p, want)
		}
		if got := f.missing(t, f.a, 10); !slices.Equal(got, []string{"h1"}) {
			t.Fatalf("missing in the new space = %v, want [h1]", got)
		}
		if err := f.s.PutEmbeddings(ctx, f.a, other, []store.Embedding{{ChunkHash: "h1", Vector: vec(1)}}); err != nil {
			t.Fatal(err)
		}
		if s := f.status(t, "a.md"); s != rag.DocReady || len(f.pending(t)) != 0 {
			t.Fatalf("re-embedded: status %s, pending %v; want ready, none", s, f.pending(t))
		}
	})

	t.Run("PendingCollectionsListsLivePendingDocumentsPerTenant", func(t *testing.T) {
		f := vecSetup(t, open)
		f.put(t, f.a, "docs", "ready.md", "r1", "h1")
		f.embed(t, f.a, store.Embedding{ChunkHash: "h1", Vector: vec(1)})
		f.put(t, f.a, "docs", "gone.md", "r1", "h2")
		if err := f.s.DeleteDocument(ctx, f.a, rag.DocRef{Collection: "docs", Path: "gone.md"}); err != nil {
			t.Fatal(err)
		}
		if got := f.pending(t); len(got) != 0 {
			t.Fatalf("ready and deleted documents only: pending = %v, want none", got)
		}
		f.put(t, f.b, "docs", "new.md", "r1", "h3")
		want := []store.TenantCollection{{TenantID: f.b.TenantID, Name: "docs"}}
		if got := f.pending(t); !slices.Equal(got, want) {
			t.Fatalf("pending = %v, want only the other tenant %v", got, want)
		}
	})

	t.Run("DocRefsMapsOnlyReadableDocumentsOfTheTenant", func(t *testing.T) {
		f := vecSetup(t, open)
		f.put(t, f.a, "docs", "a.md", "r1", "h1")
		f.put(t, f.a, "docs", "b.md", "r2", "h2")
		f.put(t, f.b, "docs", "c.md", "r1", "h3")
		id := func(p rag.Principal, path string) rag.DocumentID {
			d, err := f.s.GetDocument(ctx, p, rag.DocRef{Collection: "docs", Path: path})
			if err != nil {
				t.Fatal(err)
			}
			return d.ID
		}
		a, b, c := id(f.a, "a.md"), id(f.a, "b.md"), id(f.b, "c.md")
		cases := map[string]struct {
			p    rag.Principal
			want map[rag.DocumentID]rag.DocRef
		}{
			"reader sees its group": {reader(f.a.TenantID, "r1"), map[rag.DocumentID]rag.DocRef{a: {Collection: "docs", Path: "a.md"}}},
			"admin sees the tenant": {f.a, map[rag.DocumentID]rag.DocRef{a: {Collection: "docs", Path: "a.md"}, b: {Collection: "docs", Path: "b.md"}}},
		}
		for name, tc := range cases {
			got, err := f.s.DocRefs(ctx, tc.p, []rag.DocumentID{a, b, c})
			if err != nil || len(got) != len(tc.want) {
				t.Fatalf("%s: DocRefs = %v, %v; want %v", name, got, err, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Fatalf("%s: DocRefs = %v, want %v", name, got, tc.want)
				}
			}
		}
	})

	t.Run("DocumentContentIsReadGroupAndTenantScoped", func(t *testing.T) {
		f := vecSetup(t, open)
		ref := rag.DocRef{Collection: "docs", Path: "a.md"}
		w := store.DocumentWrite{Ref: ref, ContentHash: "a", OriginInstanceID: "origin", Content: "# A\n\nbody\n", ReadGroups: []string{"r1"}}
		if _, err := f.s.PutDocument(ctx, f.a, w); err != nil {
			t.Fatal(err)
		}
		if got, err := f.s.DocumentContent(ctx, reader(f.a.TenantID, "r1"), ref); err != nil || got != w.Content {
			t.Fatalf("reader content = %q, %v; want %q", got, err, w.Content)
		}
		for name, p := range map[string]rag.Principal{"other group": reader(f.a.TenantID, "r2"), "other tenant admin": f.b} {
			if got, err := f.s.DocumentContent(ctx, p, ref); !errors.Is(err, rag.ErrNotFound) {
				t.Fatalf("%s: content = %q, %v; want ErrNotFound", name, got, err)
			}
		}
		if err := f.s.DeleteDocument(ctx, f.a, ref); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.DocumentContent(ctx, f.a, ref); !errors.Is(err, rag.ErrNotFound) {
			t.Fatalf("tombstone content err = %v, want ErrNotFound", err)
		}
	})

	t.Run("ListEmbeddingsReturnsTheTenantsVectorsOfTheHashes", func(t *testing.T) {
		f := vecSetup(t, open)
		f.put(t, f.a, "docs", "a.md", "r1", "h1", "h2")
		other := vec(2)
		other[1] = 1
		f.embed(t, f.a, store.Embedding{ChunkHash: "h1", Vector: vec(1)}, store.Embedding{ChunkHash: "h1", Window: 1, Vector: other, Start: 10, End: 20},
			store.Embedding{ChunkHash: "h2", Vector: vec(3)})
		f.embed(t, f.b, store.Embedding{ChunkHash: "h1", Vector: vec(9)})
		got, err := f.s.ListEmbeddings(ctx, f.a, "docs", []string{"h1", "nope"})
		if err != nil || len(got) != 2 {
			t.Fatalf("ListEmbeddings = %v, %v; want the two windows of h1", got, err)
		}
		if got[0].ChunkHash != "h1" || got[0].Window != 0 || got[0].Vector[0] != 1 || got[1].Window != 1 || got[1].Vector[0] != 2 {
			t.Fatalf("ListEmbeddings = %v, want h1 windows 0 and 1 in order", got)
		}
		if got[0].Start != 0 || got[0].End != 0 || got[1].Start != 10 || got[1].End != 20 {
			t.Fatalf("ListEmbeddings ranges = %v, want 0,0 and 10,20", got)
		}
		p := rag.Principal{Subject: "u", TenantID: f.a.TenantID, Groups: []string{"r1"}}
		hits, err := f.s.KNN(ctx, p, store.VectorQuery{Space: f.vs, Collections: []string{"docs"}, Vector: other, K: 1})
		if err != nil || len(hits) != 1 || hits[0].Start != 10 || hits[0].End != 20 {
			t.Fatalf("KNN = %+v, %v; want the range of the best window", hits, err)
		}
	})
}
