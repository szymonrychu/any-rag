package storetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

func runMeta(t *testing.T, open Opener) {
	ctx := context.Background()
	ref := func(path string) rag.DocRef { return rag.DocRef{Collection: "docs", Path: path} }
	setup := func(t *testing.T, paths ...string) fixture {
		t.Helper()
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		for _, p := range paths {
			if _, err := f.s.PutDocument(ctx, f.a, write(ref(p), "h-"+p)); err != nil {
				t.Fatal(err)
			}
		}
		return f
	}
	set := func(t *testing.T, f fixture, p rag.Principal, c rag.MetaChange) bool {
		t.Helper()
		changed, err := f.s.SetMeta(ctx, p, c)
		if err != nil {
			t.Fatalf("SetMeta %+v: %v", c, err)
		}
		return changed
	}
	get := func(t *testing.T, f fixture, r rag.DocRef) rag.Document {
		t.Helper()
		d, err := f.s.GetDocument(ctx, f.a, r)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	find := func(t *testing.T, f fixture, p rag.Principal, q store.MetaFind) []string {
		t.Helper()
		refs, err := f.s.FindByMeta(ctx, p, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range refs {
			out = append(out, r.Path)
		}
		return out
	}

	t.Run("MetaAndInternalMetaAreSeparateMapsSetAndUnset", func(t *testing.T) {
		f := setup(t, "a.md")
		if d := get(t, f, ref("a.md")); d.Meta != nil || d.InternalMeta != nil || !d.MetaUpdatedAt.IsZero() {
			t.Fatalf("fresh document has meta %+v %+v at %v", d.Meta, d.InternalMeta, d.MetaUpdatedAt)
		}
		set(t, f, f.a, rag.MetaChange{Ref: ref("a.md"), Set: map[string]string{"source": "https://example.com/a", "repo-path": "docs/a.md"}})
		set(t, f, f.a, rag.MetaChange{Ref: ref("a.md"), Set: map[string]string{"uid": "42"}, Internal: true})
		d := get(t, f, ref("a.md"))
		if !maps.Equal(d.Meta, map[string]string{"source": "https://example.com/a", "repo-path": "docs/a.md"}) ||
			!maps.Equal(d.InternalMeta, map[string]string{"uid": "42"}) || d.MetaUpdatedAt.IsZero() {
			t.Fatalf("after set: meta %+v internal %+v at %v", d.Meta, d.InternalMeta, d.MetaUpdatedAt)
		}
		set(t, f, f.a, rag.MetaChange{Ref: ref("a.md"), Unset: []string{"repo-path"}, Set: map[string]string{"source": "x"}})
		if d := get(t, f, ref("a.md")); !maps.Equal(d.Meta, map[string]string{"source": "x"}) || !maps.Equal(d.InternalMeta, map[string]string{"uid": "42"}) {
			t.Errorf("after unset: meta %+v internal %+v", d.Meta, d.InternalMeta)
		}
	})

	t.Run("MetaSurvivesReingestAndIsClearedByDelete", func(t *testing.T) {
		f := setup(t, "a.md")
		set(t, f, f.a, rag.MetaChange{Ref: ref("a.md"), Set: map[string]string{"k": "v"}})
		set(t, f, f.a, rag.MetaChange{Ref: ref("a.md"), Set: map[string]string{"u": "1"}, Internal: true})
		if _, err := f.s.PutDocument(ctx, f.a, write(ref("a.md"), "h2")); err != nil {
			t.Fatal(err)
		}
		if d := get(t, f, ref("a.md")); d.Version != 2 || d.Meta["k"] != "v" || d.InternalMeta["u"] != "1" {
			t.Fatalf("after re-ingest: version %d meta %+v internal %+v", d.Version, d.Meta, d.InternalMeta)
		}
		if err := f.s.DeleteDocument(ctx, f.a, ref("a.md")); err != nil {
			t.Fatal(err)
		}
		if d := get(t, f, ref("a.md")); d.Meta != nil || d.InternalMeta != nil {
			t.Errorf("tombstone keeps meta %+v internal %+v", d.Meta, d.InternalMeta)
		}
		if _, err := f.s.PutDocument(ctx, f.a, write(ref("a.md"), "h3")); err != nil {
			t.Fatal(err)
		}
		if d := get(t, f, ref("a.md")); d.Meta != nil || d.InternalMeta != nil {
			t.Errorf("revived document has meta %+v internal %+v", d.Meta, d.InternalMeta)
		}
	})

	t.Run("ApplyMetaIsLastWriterWins", func(t *testing.T) {
		f := setup(t, "a.md")
		t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		for _, step := range []struct {
			name    string
			meta    map[string]string
			at      time.Time
			dry     bool
			changed bool
			want    map[string]string
		}{
			{"zero time is ignored", map[string]string{"k": "zero"}, time.Time{}, false, false, nil},
			{"dry run writes nothing", map[string]string{"k": "dry"}, t1, true, true, nil},
			{"first is newer than never set", map[string]string{"k": "one"}, t1, false, true, map[string]string{"k": "one"}},
			{"a tie keeps the local state", map[string]string{"k": "tie"}, t1, false, false, map[string]string{"k": "one"}},
			{"older loses", map[string]string{"k": "old"}, t1.Add(-time.Second), false, false, map[string]string{"k": "one"}},
			{"newer replaces the whole map", map[string]string{"j": "two"}, t1.Add(time.Second), false, true, map[string]string{"j": "two"}},
		} {
			changed, err := f.s.ApplyMeta(ctx, f.a, store.MetaApply{Ref: ref("a.md"), Meta: step.meta, InternalMeta: map[string]string{"u": "1"}, At: step.at}, step.dry)
			if err != nil || changed != step.changed {
				t.Fatalf("%s: changed %v, %v; want %v", step.name, changed, err, step.changed)
			}
			if d := get(t, f, ref("a.md")); !maps.Equal(d.Meta, step.want) {
				t.Fatalf("%s: meta %v, want %v", step.name, d.Meta, step.want)
			}
		}
		if _, err := f.s.ApplyMeta(ctx, reader(f.a.TenantID, "r1"), store.MetaApply{Ref: ref("a.md"), At: t1.Add(time.Hour)}, false); !errors.Is(err, rag.ErrForbidden) {
			t.Errorf("ApplyMeta by a reader = %v, want ErrForbidden", err)
		}
	})

	t.Run("ChangeAppendsFeedRowAndNoOpDoesNot", func(t *testing.T) {
		f := setup(t, "a.md")
		feed := func() int {
			cs, err := f.s.Changes(ctx, f.a, "docs", 0, 100, true)
			if err != nil {
				t.Fatal(err)
			}
			return len(cs)
		}
		before := feed()
		c := rag.MetaChange{Ref: ref("a.md"), Set: map[string]string{"k": "v"}}
		if !set(t, f, f.a, c) || feed() != before+1 {
			t.Fatalf("first set: feed %d -> %d", before, feed())
		}
		at := get(t, f, ref("a.md")).MetaUpdatedAt
		if set(t, f, f.a, c) || feed() != before+1 || !get(t, f, ref("a.md")).MetaUpdatedAt.Equal(at) {
			t.Errorf("repeated identical set changed something: feed %d", feed())
		}
	})

	t.Run("SetMetaNeedsAWriteGroup", func(t *testing.T) {
		f := setup(t, "a.md")
		c := rag.MetaChange{Ref: ref("a.md"), Set: map[string]string{"k": "v"}}
		if _, err := f.s.SetMeta(ctx, reader(f.a.TenantID, "r1"), c); !errors.Is(err, rag.ErrForbidden) {
			t.Errorf("reader: %v, want ErrForbidden", err)
		}
		if _, err := f.s.SetMeta(ctx, reader(f.a.TenantID, "zzz"), c); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("stranger: %v, want ErrNotFound", err)
		}
		if _, err := f.s.SetMeta(ctx, f.a, rag.MetaChange{Ref: ref("nope.md"), Set: c.Set}); !errors.Is(err, rag.ErrNotFound) {
			t.Errorf("missing document: %v, want ErrNotFound", err)
		}
		if _, err := f.s.SetMeta(ctx, reader(f.a.TenantID, "r1", "w1"), c); err != nil {
			t.Errorf("writer: %v", err)
		}
	})

	t.Run("LimitsAreInvalid", func(t *testing.T) {
		f := setup(t, "a.md")
		many := map[string]string{}
		for i := range rag.MetaMaxKeys + 1 {
			many[fmt.Sprintf("k%d", i)] = "v"
		}
		for name, set := range map[string]map[string]string{
			"upper case key": {"Key": "v"},
			"empty key":      {"": "v"},
			"long key":       {strings.Repeat("k", rag.MetaMaxKeyLen+1): "v"},
			"space in key":   {"a b": "v"},
			"long value":     {"k": strings.Repeat("v", rag.MetaMaxValueBytes+1)},
			"too many keys":  many,
		} {
			if _, err := f.s.SetMeta(ctx, f.a, rag.MetaChange{Ref: ref("a.md"), Set: set}); !errors.Is(err, rag.ErrInvalid) {
				t.Errorf("%s: %v, want ErrInvalid", name, err)
			}
		}
		edge := map[string]string{strings.Repeat("k", rag.MetaMaxKeyLen): strings.Repeat("v", rag.MetaMaxValueBytes), "a.b_c-1": ""}
		if _, err := f.s.SetMeta(ctx, f.a, rag.MetaChange{Ref: ref("a.md"), Set: edge}); err != nil {
			t.Errorf("limits exactly met: %v", err)
		}
	})

	t.Run("FindByMetaMatchesKeyValueScopeAndAccess", func(t *testing.T) {
		f := setup(t, "a.md", "b.md", "c.md")
		secret := write(ref("secret.md"), "hs")
		secret.ReadGroups, secret.WriteGroups = []string{"x"}, []string{"x"}
		if _, err := f.s.PutDocument(ctx, f.a, secret); err != nil {
			t.Fatal(err)
		}
		set(t, f, f.a, rag.MetaChange{Ref: ref("a.md"), Set: map[string]string{"uid": "1"}, Internal: true})
		set(t, f, f.a, rag.MetaChange{Ref: ref("b.md"), Set: map[string]string{"uid": "2.x"}, Internal: true})
		set(t, f, f.a, rag.MetaChange{Ref: ref("c.md"), Set: map[string]string{"uid": "1"}})
		set(t, f, f.a, rag.MetaChange{Ref: ref("secret.md"), Set: map[string]string{"uid": "1"}, Internal: true})
		one, two := "1", "2.x"
		for name, tc := range map[string]struct {
			p    rag.Principal
			q    store.MetaFind
			want []string
		}{
			"internal key":         {f.a, store.MetaFind{Internal: true, Key: "uid"}, []string{"a.md", "b.md", "secret.md"}},
			"internal key value":   {f.a, store.MetaFind{Internal: true, Key: "uid", Value: &one}, []string{"a.md", "secret.md"}},
			"value with a dot":     {f.a, store.MetaFind{Internal: true, Key: "uid", Value: &two}, []string{"b.md"}},
			"public map is apart":  {f.a, store.MetaFind{Key: "uid", Value: &one}, []string{"c.md"}},
			"unknown key":          {f.a, store.MetaFind{Internal: true, Key: "nope"}, nil},
			"unreadable is hidden": {reader(f.a.TenantID, "r1"), store.MetaFind{Internal: true, Key: "uid"}, []string{"a.md", "b.md"}},
		} {
			if got := find(t, f, tc.p, tc.q); !slices.Equal(got, tc.want) {
				t.Errorf("%s: %v, want %v", name, got, tc.want)
			}
		}
		if got := find(t, f, f.b, store.MetaFind{Internal: true, Key: "uid"}); len(got) != 0 {
			t.Errorf("other tenant found %v", got)
		}
		if err := f.s.DeleteDocument(ctx, f.a, ref("a.md")); err != nil {
			t.Fatal(err)
		}
		if got := find(t, f, f.a, store.MetaFind{Internal: true, Key: "uid", Value: &one}); !slices.Equal(got, []string{"secret.md"}) {
			t.Errorf("after delete: %v", got)
		}
		if _, err := f.s.FindByMeta(ctx, f.a, store.MetaFind{Key: "Bad Key"}); !errors.Is(err, rag.ErrInvalid) {
			t.Errorf("bad key: %v, want ErrInvalid", err)
		}
	})

	t.Run("FindByMetaPagesInOrder", func(t *testing.T) {
		f := setup(t, "a.md", "b.md", "c.md", "d.md", "e.md")
		for _, p := range []string{"a.md", "b.md", "c.md", "d.md", "e.md"} {
			set(t, f, f.a, rag.MetaChange{Ref: ref(p), Set: map[string]string{"k": "v"}})
		}
		var got []string
		var after rag.DocRef
		for pages := 0; ; pages++ {
			refs, err := f.s.FindByMeta(ctx, f.a, store.MetaFind{Key: "k", After: after, Limit: 2})
			if err != nil {
				t.Fatal(err)
			}
			if len(refs) == 0 {
				if pages != 3 {
					t.Errorf("%d non-empty pages, want 3", pages)
				}
				break
			}
			for _, r := range refs {
				got = append(got, r.Path)
			}
			after = refs[len(refs)-1]
		}
		if !slices.Equal(got, []string{"a.md", "b.md", "c.md", "d.md", "e.md"}) {
			t.Errorf("paged %v", got)
		}
	})
}
