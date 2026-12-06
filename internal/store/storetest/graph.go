package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

func runGraph(t *testing.T, open Opener) {
	ctx := context.Background()
	ref := func(col, path string) rag.DocRef { return rag.DocRef{Collection: col, Path: path} }
	link := func(from, to rag.DocRef, rel rag.Relation) store.Edge {
		return store.Edge{From: from, To: to, Relation: rel}
	}
	// graphFixture has docs a, b, c, d (read r1/r2, write w1), a private doc readable and
	// writable only by "x", and doc x in a second collection.
	type graphFixture struct {
		fixture
		editor, viewer, stranger rag.Principal
		id                       func(rag.DocRef) rag.DocumentID
	}
	setupGraph := func(t *testing.T) graphFixture {
		t.Helper()
		f := graphFixture{fixture: setup(t, open)}
		f.collection(t, f.a, "docs")
		f.collection(t, f.a, "other")
		for _, r := range []rag.DocRef{ref("docs", "a.md"), ref("docs", "b.md"), ref("docs", "c.md"), ref("docs", "d.md"), ref("other", "x.md")} {
			if _, err := f.s.PutDocument(ctx, f.a, write(r, "h-"+r.Path)); err != nil {
				t.Fatal(err)
			}
		}
		secret := write(ref("docs", "secret.md"), "h-secret")
		secret.ReadGroups, secret.WriteGroups = []string{"x"}, []string{"x"}
		if _, err := f.s.PutDocument(ctx, f.a, secret); err != nil {
			t.Fatal(err)
		}
		f.editor = reader(f.a.TenantID, "r1", "w1")
		f.viewer = reader(f.a.TenantID, "r1")
		f.stranger = reader(f.a.TenantID, "zzz")
		f.id = func(r rag.DocRef) rag.DocumentID {
			d, err := f.s.GetDocument(ctx, f.a, r)
			if err != nil {
				t.Fatal(err)
			}
			return d.ID
		}
		return f
	}
	mustLink := func(t *testing.T, f graphFixture, p rag.Principal, e store.Edge) {
		t.Helper()
		if _, err := f.s.Link(ctx, p, e); err != nil {
			t.Fatalf("link %v: %v", e, err)
		}
	}
	edgeCount := func(t *testing.T, f graphFixture, p rag.Principal, r rag.DocRef) int {
		t.Helper()
		es, err := f.s.Edges(ctx, p, []rag.DocumentID{f.id(r)})
		if err != nil {
			t.Fatal(err)
		}
		return len(es)
	}
	a, b, c, d := ref("docs", "a.md"), ref("docs", "b.md"), ref("docs", "c.md"), ref("docs", "d.md")

	t.Run("EdgesFollowReadAccessAndEndpointLifecycle", func(t *testing.T) {
		f := setupGraph(t)
		secret, x := ref("docs", "secret.md"), ref("other", "x.md")

		if ok, err := f.s.Link(ctx, f.editor, link(a, b, rag.RelationBuildsOn)); err != nil || !ok {
			t.Fatalf("first link = %v, %v", ok, err)
		}
		if ok, err := f.s.Link(ctx, f.editor, link(a, b, rag.RelationBuildsOn)); err != nil || ok {
			t.Fatalf("repeated link = %v, %v, want false", ok, err)
		}
		es, err := f.s.Edges(ctx, f.editor, []rag.DocumentID{f.id(b)})
		if err != nil || len(es) != 1 || es[0].From != a || es[0].To != b || es[0].Relation != rag.RelationBuildsOn ||
			es[0].Origin != store.OriginManual || es[0].CreatedBy != "r" || es[0].CreatedAt.IsZero() || es[0].FromID != f.id(a) || es[0].ToID != f.id(b) {
			t.Fatalf("edges of the target = %+v, %v", es, err)
		}

		for name, tc := range map[string]struct {
			p    rag.Principal
			e    store.Edge
			want error
		}{
			"reader of from cannot write it": {f.viewer, link(a, c, ""), rag.ErrForbidden},
			"unreadable from":                {f.stranger, link(a, c, ""), rag.ErrNotFound},
			"unreadable to":                  {f.editor, link(a, secret, ""), rag.ErrNotFound},
			"missing to":                     {f.editor, link(a, ref("docs", "nope.md"), ""), rag.ErrNotFound},
			"bad relation":                   {f.editor, link(a, c, "friends"), rag.ErrInvalid},
			"self link":                      {f.editor, link(a, a, ""), rag.ErrInvalid},
		} {
			if _, err := f.s.Link(ctx, tc.p, tc.e); !errors.Is(err, tc.want) {
				t.Errorf("%s: error = %v, want %v", name, err, tc.want)
			}
		}

		// Edges to a document the reader cannot see stay hidden from them.
		mustLink(t, f, f.a, link(a, secret, ""))
		if n := edgeCount(t, f, f.editor, a); n != 1 {
			t.Errorf("editor sees %d edges of a, want 1 (the secret one hidden)", n)
		}
		if n := edgeCount(t, f, f.a, a); n != 2 {
			t.Errorf("admin sees %d edges of a, want 2", n)
		}

		// A tombstoned endpoint hides the edge; writing the path again revives it.
		if err := f.s.DeleteDocument(ctx, f.a, b); err != nil {
			t.Fatal(err)
		}
		if n := edgeCount(t, f, f.editor, a); n != 0 {
			t.Errorf("edges of a with b deleted = %d, want 0", n)
		}
		if _, err := f.s.PutDocument(ctx, f.a, write(b, "h-b2")); err != nil {
			t.Fatal(err)
		}
		if n := edgeCount(t, f, f.editor, a); n != 1 {
			t.Errorf("edges of a with b revived = %d, want 1", n)
		}

		// Deleting a collection removes the edges into it.
		mustLink(t, f, f.a, link(a, x, rag.RelationSeeAlso))
		if n := edgeCount(t, f, f.editor, a); n != 2 {
			t.Fatalf("edges of a before collection delete = %d, want 2", n)
		}
		if err := f.s.DeleteCollection(ctx, f.a, "other"); err != nil {
			t.Fatal(err)
		}
		if n := edgeCount(t, f, f.editor, a); n != 1 {
			t.Errorf("edges of a after collection delete = %d, want 1", n)
		}

		// Unlink: the writer removes by relation or all, a second call removes nothing.
		if _, err := f.s.Unlink(ctx, f.viewer, a, b, ""); !errors.Is(err, rag.ErrForbidden) {
			t.Errorf("unlink by a reader: %v, want ErrForbidden", err)
		}
		if n, err := f.s.Unlink(ctx, f.editor, a, b, rag.RelationSeeAlso); err != nil || n != 0 {
			t.Errorf("unlink of another relation = %d, %v, want 0", n, err)
		}
		if n, err := f.s.Unlink(ctx, f.editor, a, b, ""); err != nil || n != 1 {
			t.Errorf("unlink = %d, %v, want 1", n, err)
		}
		if n := edgeCount(t, f, f.editor, a); n != 0 {
			t.Errorf("edges of a after unlink = %d, want 0", n)
		}
		if nodes, _, err := f.s.GraphMap(ctx, f.editor, nil, 0); err != nil || len(nodes) != 0 {
			t.Errorf("graph map after unlink = %+v, %v, want empty", nodes, err)
		}
		// Linking again revives the unlinked edge.
		if ok, err := f.s.Link(ctx, f.editor, link(a, b, "")); err != nil || !ok {
			t.Errorf("relink = %v, %v, want true", ok, err)
		}
		if n := edgeCount(t, f, f.editor, a); n != 1 {
			t.Errorf("edges of a after relink = %d, want 1", n)
		}
	})

	t.Run("GraphMapRanksByDegreeAndKeepsOnlyEdgesAmongTheTop", func(t *testing.T) {
		f := setupGraph(t)
		mustLink(t, f, f.editor, link(a, b, ""))
		mustLink(t, f, f.editor, link(c, b, ""))
		mustLink(t, f, f.editor, link(d, b, ""))
		mustLink(t, f, f.editor, link(a, c, ""))
		mustLink(t, f, f.a, link(a, ref("docs", "secret.md"), ""))

		nodes, edges, err := f.s.GraphMap(ctx, f.editor, nil, 2)
		if err != nil || len(nodes) != 2 || nodes[0].Ref != b || nodes[0].Degree != 3 || nodes[1].Ref != a || nodes[1].Degree != 2 {
			t.Fatalf("top 2 = %+v, %v (want b degree 3, a degree 2 with the hidden edge uncounted)", nodes, err)
		}
		if len(edges) != 1 || edges[0].From != a || edges[0].To != b {
			t.Errorf("edges among the top 2 = %+v, want a -> b", edges)
		}
		nodes, edges, err = f.s.GraphMap(ctx, f.editor, []string{"docs"}, 0)
		if err != nil || len(nodes) != 4 || nodes[2].Ref != c || nodes[3].Ref != d || len(edges) != 4 {
			t.Errorf("full map = %+v, %d edges, %v (want b, a, c, d and 4 edges)", nodes, len(edges), err)
		}
		if nodes, _, err := f.s.GraphMap(ctx, f.editor, []string{"other"}, 0); err != nil || len(nodes) != 0 {
			t.Errorf("map of a collection without links = %+v, %v", nodes, err)
		}
	})

	t.Run("LinkChangesAppendOneFeedRowPerEndpointOnlyWhenTheEdgeSetChanges", func(t *testing.T) {
		f := setupGraph(t)
		feed := func(doc rag.DocRef) int {
			cs, err := f.s.Changes(ctx, f.a, "docs", 0, 0, true)
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, c := range cs {
				if c.DocumentID == f.id(doc) {
					n++
				}
			}
			return n
		}
		// Each document starts with the one row of its own write.
		check := func(step string, want int) {
			t.Helper()
			if gotA, gotB := feed(a), feed(b); gotA != want || gotB != want {
				t.Errorf("%s: feed rows for a, b = %d, %d, want %d each", step, gotA, gotB, want)
			}
		}
		mustLink(t, f, f.editor, link(a, b, ""))
		mustLink(t, f, f.editor, link(a, b, ""))
		check("two identical links", 2)
		for range 2 {
			if _, err := f.s.Unlink(ctx, f.editor, a, b, ""); err != nil {
				t.Fatal(err)
			}
		}
		check("unlink twice", 3)
		mustLink(t, f, f.editor, link(a, b, ""))
		check("relink", 4)
	})

	t.Run("ApplyEdgeKeepsTheSenderTimeAndDeletedWinsATie", func(t *testing.T) {
		f := setupGraph(t)
		t1 := time.Date(2026, 12, 6, 10, 0, 0, 123_000_000, time.UTC)
		live := func() []store.Edge {
			es, err := f.s.SyncEdges(ctx, f.editor, f.id(a))
			if err != nil {
				t.Fatal(err)
			}
			return es
		}
		for _, step := range []struct {
			name    string
			at      time.Time
			deleted bool
			dry     bool
			changed bool
			gone    bool // the edge here is unlinked after the step
		}{
			{"absent edge added with the sender time", t1, false, false, true, false},
			{"older unlink ignored", t1.Add(-time.Second), true, false, false, false},
			{"same millisecond live ignored", t1.Add(400 * time.Microsecond), false, false, false, false},
			{"tie unlink wins", t1, true, false, true, true},
			{"tie link loses", t1, false, false, false, true},
			{"newer link on a dry run writes nothing", t1.Add(time.Second), false, true, true, true},
			{"newer link revives", t1.Add(time.Second), false, false, true, false},
		} {
			e := store.Edge{From: a, To: b, Relation: rag.RelationRelatesTo, Origin: store.OriginIngest, UpdatedAt: step.at, Deleted: step.deleted}
			changed, err := f.s.ApplyEdge(ctx, f.editor, e, step.dry)
			if err != nil || changed != step.changed {
				t.Fatalf("%s: changed = %v, %v; want %v", step.name, changed, err, step.changed)
			}
			es := live()
			if len(es) != 1 || es[0].Deleted != step.gone {
				t.Fatalf("%s: edges = %+v; want one, deleted %v", step.name, es, step.gone)
			}
		}
		if es := live(); !es[0].UpdatedAt.Equal(t1.Add(time.Second)) || es[0].Origin != store.OriginIngest {
			t.Errorf("edge = %+v; want the sender time and origin", es[0])
		}
		if _, err := f.s.ApplyEdge(ctx, f.viewer, store.Edge{From: c, To: d, Relation: rag.RelationRelatesTo, Origin: store.OriginManual, UpdatedAt: t1}, false); !errors.Is(err, rag.ErrForbidden) {
			t.Errorf("apply without write on from = %v; want forbidden", err)
		}
	})
}
