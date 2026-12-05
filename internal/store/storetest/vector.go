package storetest

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

const vecDims = 16

var vecSpace = embed.Space{Provider: "stub", Model: "vec", Dims: vecDims}

// vecFixture is a fixture with a vecDims space and a "docs" collection in it
// for both tenants.
type vecFixture struct {
	fixture
	vs rag.SpaceID
}

func vecSetup(t *testing.T, open Opener) vecFixture {
	t.Helper()
	f := vecFixture{fixture: setup(t, open)}
	var err error
	if f.vs, err = f.s.RegisterSpace(context.Background(), vecSpace, 256); err != nil {
		t.Fatal(err)
	}
	for _, p := range []rag.Principal{f.a, f.b} {
		if _, err := f.s.CreateCollection(context.Background(), p, rag.CollectionSpec{Name: "docs"}, f.vs); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// put writes a single-group document with one chunk per hash (chunk id = path + index).
func (f vecFixture) put(t *testing.T, p rag.Principal, collection, path, group string, hashes ...string) {
	t.Helper()
	w := store.DocumentWrite{Ref: rag.DocRef{Collection: collection, Path: path}, ContentHash: path, OriginInstanceID: "origin", ReadGroups: []string{group}}
	for i, h := range hashes {
		w.Chunks = append(w.Chunks, rag.Chunk{ID: rag.ChunkID(fmt.Sprintf("%s#%d", path, i)), Ordinal: i, Kind: rag.KindParagraph, ChunkHash: h, Text: h})
	}
	if _, err := f.s.PutDocument(context.Background(), p, w); err != nil {
		t.Fatal(err)
	}
}

func (f vecFixture) embed(t *testing.T, p rag.Principal, es ...store.Embedding) {
	t.Helper()
	if err := f.s.PutEmbeddings(context.Background(), p, f.vs, es); err != nil {
		t.Fatal(err)
	}
}

func randomVector(r *rand.Rand) []float32 {
	v := make([]float32, vecDims)
	for i := range v {
		v[i] = float32(r.NormFloat64())
	}
	return v
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	return dot / math.Sqrt(na*nb)
}

func hitIDs(hits []store.VectorHit) []rag.ChunkID {
	ids := make([]rag.ChunkID, len(hits))
	for i, h := range hits {
		ids[i] = h.ChunkID
	}
	return ids
}

// RunVector executes the vector conformance suite (part 2). An exact index
// must return the brute-force answer; an approximate one must reach a mean
// recall at 10 of at least 0.95.
func RunVector(t *testing.T, open Opener, exact bool) {
	ctx := context.Background()

	t.Run("KNNMatchesBruteForceWithWindowMaxScoring", func(t *testing.T) {
		f := vecSetup(t, open)
		r := rand.New(rand.NewPCG(1, 2))
		windows := map[rag.ChunkID][][]float32{}
		var es []store.Embedding
		for d := range 200 {
			path := fmt.Sprintf("d%03d.md", d)
			hashes := []string{path + "/0", path + "/1", path + "/2"}
			f.put(t, f.a, "docs", path, "r1", hashes...)
			for i, h := range hashes {
				for w := range 1 + (d+i)%3 {
					v := randomVector(r)
					es = append(es, store.Embedding{ChunkHash: h, Window: w, Vector: v})
					id := rag.ChunkID(fmt.Sprintf("%s#%d", path, i))
					windows[id] = append(windows[id], v)
				}
			}
		}
		f.embed(t, f.a, es...)
		p := rag.Principal{Subject: "u", TenantID: f.a.TenantID, Groups: []string{"r1"}}
		const queries, k = 20, 10
		found := 0
		for range queries {
			q := randomVector(r)
			want := make([]store.VectorHit, 0, len(windows))
			for id, vs := range windows {
				best := -2.0
				for _, v := range vs {
					best = max(best, cosine(q, v))
				}
				want = append(want, store.VectorHit{ChunkID: id, Score: best})
			}
			slices.SortFunc(want, func(a, b store.VectorHit) int { return cmp.Compare(b.Score, a.Score) })
			want = want[:k]
			got, err := f.s.KNN(ctx, p, store.VectorQuery{Space: f.vs, Collections: []string{"docs"}, Vector: q, K: k})
			if err != nil || len(got) != k {
				t.Fatalf("KNN = %d hits, %v; want %d", len(got), err, k)
			}
			if exact {
				for i := range want {
					if got[i].ChunkID != want[i].ChunkID || math.Abs(got[i].Score-want[i].Score) > 1e-4 {
						t.Fatalf("hit %d = %+v, want %+v (got %v, want %v)", i, got[i], want[i], hitIDs(got), hitIDs(want))
					}
				}
			}
			for _, w := range want {
				if slices.Contains(hitIDs(got), w.ChunkID) {
					found++
				}
			}
		}
		if recall := float64(found) / (queries * k); recall < 0.95 {
			t.Errorf("recall at %d = %.3f, want >= 0.95", k, recall)
		}
	})

	t.Run("KNNFiltersReadGroupsInsideTheQuery", func(t *testing.T) {
		f := vecSetup(t, open)
		if _, err := f.s.CreateCollection(ctx, f.a, rag.CollectionSpec{Name: "else"}, f.vs); err != nil {
			t.Fatal(err)
		}
		r := rand.New(rand.NewPCG(3, 4))
		q := make([]float32, vecDims)
		q[0] = 1
		near := func() []float32 { // closer to q than any open vector
			v := randomVector(r)
			for i := range v {
				v[i] *= 0.01
			}
			v[0] = 1
			return v
		}
		var es []store.Embedding
		for i := range 30 { // the 30 nearest windows are all secret
			h := fmt.Sprintf("secret%d", i)
			f.put(t, f.a, "docs", h+".md", "r2", h)
			es = append(es, store.Embedding{ChunkHash: h, Vector: near()})
		}
		for i := range 3 {
			h := fmt.Sprintf("open%d", i)
			f.put(t, f.a, "docs", h+".md", "r1", h)
			v := make([]float32, vecDims)
			v[0], v[1] = 1, float32(i+1)
			es = append(es, store.Embedding{ChunkHash: h, Vector: v})
		}
		f.put(t, f.a, "docs", "shared.md", "r1", "secret0")                // same hash as a secret chunk
		f.put(t, f.a, "docs", "pending.md", "r1", "secret1", "unembedded") // never ready
		f.put(t, f.a, "else", "else.md", "r1", "secret2")                  // outside the queried collection
		f.embed(t, f.a, es...)
		f.put(t, f.b, "docs", "b.md", "r1", "theirs")
		f.embed(t, f.b, store.Embedding{ChunkHash: "theirs", Vector: q})

		query := store.VectorQuery{Space: f.vs, Collections: []string{"docs"}, Vector: q, K: 5}
		reader := rag.Principal{Subject: "u", TenantID: f.a.TenantID, Groups: []string{"r1", "nobody"}}
		got, err := f.s.KNN(ctx, reader, query)
		want := []rag.ChunkID{"shared.md#0", "open0.md#0", "open1.md#0", "open2.md#0"}
		if err != nil || !slices.Equal(hitIDs(got), want) {
			t.Errorf("reader hits = %v, %v; want %v", hitIDs(got), err, want)
		}
		if got, _ := f.s.KNN(ctx, rag.Principal{TenantID: f.a.TenantID}, query); len(got) != 0 {
			t.Errorf("principal without groups sees %v", hitIDs(got))
		}
		query.K = 100
		admin := rag.Principal{Subject: "root", TenantID: f.a.TenantID, Admin: true}
		if got, _ := f.s.KNN(ctx, admin, query); len(got) != 34 {
			t.Errorf("admin sees %d hits, want 34 (30 secret, shared, 3 open): %v", len(got), hitIDs(got))
		}
		wild := rag.Principal{Subject: "w", TenantID: f.a.TenantID, Groups: []string{rag.WildcardGroup}}
		if got, _ := f.s.KNN(ctx, wild, query); len(got) != 0 {
			t.Errorf("literal * group without AllGroups sees %v", hitIDs(got))
		}
		wild.AllGroups = true // trusted flag, as the local loader sets it
		if got, _ := f.s.KNN(ctx, wild, query); len(got) != 34 {
			t.Errorf("AllGroups principal sees %d hits, want 34: %v", len(got), hitIDs(got))
		}
		wild.TenantID = f.b.TenantID
		if got, _ := f.s.KNN(ctx, wild, query); len(got) != 1 {
			t.Errorf("AllGroups principal of tenant b sees %v, want only its own", hitIDs(got))
		}
	})

	t.Run("KNNReturnsOnlyTheQueriedSpace", func(t *testing.T) {
		f := vecSetup(t, open)
		small, err := f.s.RegisterSpace(ctx, embed.Space{Provider: "stub", Model: "small", Dims: 4}, 256)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.CreateCollection(ctx, f.a, rag.CollectionSpec{Name: "small"}, small); err != nil {
			t.Fatal(err)
		}
		v := make([]float32, vecDims)
		v[0] = 1
		f.put(t, f.a, "docs", "big.md", "r1", "same", "big")
		f.put(t, f.a, "small", "small.md", "r1", "same", "small")
		f.embed(t, f.a, store.Embedding{ChunkHash: "same", Vector: v}, store.Embedding{ChunkHash: "big", Vector: v})
		if err := f.s.PutEmbeddings(ctx, f.a, small, []store.Embedding{{ChunkHash: "same", Vector: v[:4]}, {ChunkHash: "small", Vector: v[:4]}}); err != nil {
			t.Fatal(err)
		}
		reader := rag.Principal{Subject: "u", TenantID: f.a.TenantID, Groups: []string{"r1"}}
		for _, c := range []struct {
			space rag.SpaceID
			col   string
			q     []float32
			want  []rag.ChunkID
		}{{f.vs, "docs", v, []rag.ChunkID{"big.md#0", "big.md#1"}}, {small, "small", v[:4], []rag.ChunkID{"small.md#0", "small.md#1"}}} {
			got, err := f.s.KNN(ctx, reader, store.VectorQuery{Space: c.space, Collections: []string{c.col}, Vector: c.q, K: 10})
			if err != nil || !slices.Equal(hitIDs(got), c.want) {
				t.Errorf("KNN in %s = %v, %v; want %v", c.col, hitIDs(got), err, c.want)
			}
		}
	})

	t.Run("DocumentIsReadyOnceEveryChunkHashHasAnEmbedding", func(t *testing.T) {
		f := vecSetup(t, open)
		status := func(path string) rag.DocStatus {
			d, err := f.s.GetDocument(ctx, f.a, rag.DocRef{Collection: "docs", Path: path})
			if err != nil {
				t.Fatal(err)
			}
			return d.Status
		}
		v := make([]float32, vecDims)
		v[0] = 1
		f.put(t, f.a, "docs", "a.md", "r1", "h1", "h2")
		f.embed(t, f.a, store.Embedding{ChunkHash: "h1", Vector: v})
		if got := status("a.md"); got != rag.DocPending {
			t.Errorf("status with one of two hashes embedded = %s", got)
		}
		f.embed(t, f.a, store.Embedding{ChunkHash: "h2", Vector: v})
		f.put(t, f.a, "docs", "b.md", "r1", "h1") // content already embedded
		if a, b := status("a.md"), status("b.md"); a != rag.DocReady || b != rag.DocPending {
			t.Errorf("status a = %s, b = %s; want ready, pending", a, b)
		}
		f.embed(t, f.a)
		if got := status("b.md"); got != rag.DocReady {
			t.Errorf("status of b after an empty PutEmbeddings = %s", got)
		}
		if err := f.s.PutEmbeddings(ctx, f.a, f.vs, []store.Embedding{{ChunkHash: "h3", Vector: v[:3]}}); err == nil {
			t.Error("PutEmbeddings accepted a vector of the wrong size")
		}
		if _, err := f.s.KNN(ctx, f.a, store.VectorQuery{Space: f.vs, Collections: []string{"docs"}, Vector: v[:3], K: 1}); err == nil {
			t.Error("KNN accepted a query vector of the wrong size")
		}
	})
}
