package storetest

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

func lexIDs(hits []store.LexicalHit) []rag.ChunkID {
	ids := make([]rag.ChunkID, len(hits))
	for i, h := range hits {
		ids[i] = h.ChunkID
	}
	return ids
}

// RunLexical executes the lexical conformance suite (part 3).
func RunLexical(t *testing.T, open Opener) {
	ctx := context.Background()
	search := func(f vecFixture, p rag.Principal, k int, query string) []rag.ChunkID {
		t.Helper()
		hits, err := f.s.Lexical(ctx, p, store.LexicalQuery{Collections: []string{"docs"}, Query: query, K: k})
		if err != nil {
			t.Fatalf("Lexical(%q): %v", query, err)
		}
		return lexIDs(hits)
	}

	t.Run("LexicalMatchesAllWordsAndRanksByRelevance", func(t *testing.T) {
		f := vecSetup(t, open)
		f.put(t, f.a, "docs", "one.md", "r1", "ERR_CONN_RESET happened once")
		f.put(t, f.a, "docs", "many.md", "r1", "ERR_CONN_RESET ERR_CONN_RESET ERR_CONN_RESET")
		f.put(t, f.a, "docs", "other.md", "r1", "ERR_TIMEOUT only")
		f.put(t, f.a, "docs", "both.md", "r1", "ERR_TIMEOUT after ERR_CONN_RESET")
		reader := rag.Principal{Subject: "u", TenantID: f.a.TenantID, Groups: []string{"r1"}}
		got := search(f, reader, 3, "ERR_CONN_RESET") // K is filled by all-words matches; the order of the two single mentions is the engine's own
		if len(got) != 3 || got[0] != "many.md#0" || slices.Contains(got, "other.md#0") {
			t.Errorf("single word = %v, want many.md first, other.md absent", got)
		}
		if got := search(f, reader, 10, "ERR_TIMEOUT ERR_CONN_RESET"); len(got) != 4 || got[0] != "both.md#0" {
			t.Errorf("two words = %v, want both.md first, then the chunks matching one word", got)
		}
		if got, want := search(f, reader, 1, "ERR_TIMEOUT ERR_CONN_RESET"), []rag.ChunkID{"both.md#0"}; !slices.Equal(got, want) {
			t.Errorf("two words K=1 = %v, want %v (all words first)", got, want)
		}
		if got := search(f, reader, 1, "ERR_CONN_RESET"); len(got) != 1 {
			t.Errorf("K=1 returned %v", got)
		}
	})

	t.Run("LexicalFindsQuestionsAndHeadingAndPathWords", func(t *testing.T) {
		f := vecSetup(t, open)
		w := store.DocumentWrite{Ref: rag.DocRef{Collection: "docs", Path: "guides/kubernetes-setup.md"}, ContentHash: "h",
			OriginInstanceID: "origin", ReadGroups: []string{"r1"}, Chunks: []rag.Chunk{{ID: "setup#0", Kind: rag.KindParagraph,
				ChunkHash: "h", HeadingPath: "Installation > Helm", Text: "Apply the chart with the release name."}}}
		if _, err := f.s.PutDocument(ctx, f.a, w); err != nil {
			t.Fatal(err)
		}
		reader := rag.Principal{Subject: "u", TenantID: f.a.TenantID, Groups: []string{"r1"}}
		for _, q := range []string{"how do I apply the chart to my cluster?", "installation", "kubernetes"} {
			if got, want := search(f, reader, 5, q), []rag.ChunkID{"setup#0"}; !slices.Equal(got, want) {
				t.Errorf("query %q = %v, want %v", q, got, want)
			}
		}
	})

	t.Run("LexicalSurvivesQuerySyntax", func(t *testing.T) {
		f := vecSetup(t, open)
		f.put(t, f.a, "docs", "x.md", "r1", "plain words here") // no query word in the path either
		reader := rag.Principal{Subject: "u", TenantID: f.a.TenantID, Groups: []string{"r1"}}
		for _, q := range []string{`"`, `a" OR "b`, `*`, `NEAR(`, `col:val`, `   `, ``} {
			if got := search(f, reader, 5, q); len(got) != 0 {
				t.Errorf("query %q matched %v", q, got)
			}
		}
	})

	t.Run("LexicalFiltersReadGroupsInsideTheQuery", func(t *testing.T) {
		f := vecSetup(t, open)
		for i := range 30 { // the 30 best matches are all secret
			f.put(t, f.a, "docs", fmt.Sprintf("s%d.md", i), "r2", fmt.Sprintf("needle needle needle secret%d", i))
		}
		f.put(t, f.a, "docs", "open.md", "r1", "needle in a haystack with many other words")
		f.put(t, f.b, "docs", "b.md", "r1", "needle needle needle theirs")
		reader := rag.Principal{Subject: "u", TenantID: f.a.TenantID, Groups: []string{"r1", "nobody"}}
		if got, want := search(f, reader, 3, "needle"), []rag.ChunkID{"open.md#0"}; !slices.Equal(got, want) {
			t.Errorf("reader hits = %v, want %v", got, want)
		}
		if got := search(f, rag.Principal{TenantID: f.a.TenantID}, 3, "needle"); len(got) != 0 {
			t.Errorf("principal without groups sees %v", got)
		}
		admin := rag.Principal{Subject: "root", TenantID: f.a.TenantID, Admin: true}
		if got := search(f, admin, 100, "needle"); len(got) != 31 {
			t.Errorf("admin sees %d hits, want 31", len(got))
		}
		wild := rag.Principal{Subject: "w", TenantID: f.a.TenantID, Groups: []string{rag.WildcardGroup}}
		if got := search(f, wild, 100, "needle"); len(got) != 0 {
			t.Errorf("literal * group without AllGroups sees %v", got)
		}
		wild.AllGroups = true
		if got := search(f, wild, 100, "needle"); len(got) != 31 {
			t.Errorf("AllGroups principal sees %d hits, want 31", len(got))
		}
		wild.TenantID = f.b.TenantID
		if got, want := search(f, wild, 100, "needle"), []rag.ChunkID{"b.md#0"}; !slices.Equal(got, want) {
			t.Errorf("AllGroups principal of tenant b sees %v, want %v", got, want)
		}
	})

	t.Run("LexicalSkipsDeletedDocumentsAndFindsPendingOnes", func(t *testing.T) {
		f := vecSetup(t, open)
		f.put(t, f.a, "docs", "gone.md", "r1", "ephemeral token")
		f.put(t, f.a, "docs", "pending.md", "r1", "ephemeral token again")
		if err := f.s.DeleteDocument(ctx, f.a, rag.DocRef{Collection: "docs", Path: "gone.md"}); err != nil {
			t.Fatal(err)
		}
		reader := rag.Principal{Subject: "u", TenantID: f.a.TenantID, Groups: []string{"r1"}}
		if got, want := search(f, reader, 5, "ephemeral"), []rag.ChunkID{"pending.md#0"}; !slices.Equal(got, want) {
			t.Errorf("hits = %v, want %v", got, want)
		}
	})
}
