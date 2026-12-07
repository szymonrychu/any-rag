package access

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
)

func rules(t *testing.T, admins []string, rs ...config.AccessRule) *Rules {
	t.Helper()
	r, err := New(config.Access{Admins: admins, Rules: rs})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestMatchGlobs(t *testing.T) {
	tests := []struct {
		name, collection, path string
		ref                    rag.DocRef
		want                   bool
	}{
		{"star collection", "*", "**", rag.DocRef{Collection: "docs", Path: "a/b/c.md"}, true},
		{"exact collection", "docs", "**", rag.DocRef{Collection: "other", Path: "a.md"}, false},
		{"single star stays in segment", "*", "*.md", rag.DocRef{Collection: "d", Path: "a/b.md"}, false},
		{"single star matches file", "*", "*.md", rag.DocRef{Collection: "d", Path: "b.md"}, true},
		{"double star any depth", "*", "guides/**", rag.DocRef{Collection: "d", Path: "guides/x/y/z.md"}, true},
		{"double star zero segments", "*", "guides/**/z.md", rag.DocRef{Collection: "d", Path: "guides/z.md"}, true},
		{"case sensitive path", "*", "Docs/**", rag.DocRef{Collection: "d", Path: "docs/a.md"}, false},
		{"case sensitive collection", "Docs", "**", rag.DocRef{Collection: "docs", Path: "a.md"}, false},
		{"trailing double star matches own directory", "*", "docs/**", rag.DocRef{Collection: "d", Path: "docs"}, true},
		{"double star suffix is not recursive", "*", "**.md", rag.DocRef{Collection: "d", Path: "a/b.md"}, false},
		{"double star suffix matches top level", "*", "**.md", rag.DocRef{Collection: "d", Path: "b.md"}, true},
		{"empty segment does not match star", "*", "docs/*/a.md", rag.DocRef{Collection: "d", Path: "docs//a.md"}, false},
		{"leading slash is a distinct path", "*", "docs/**", rag.DocRef{Collection: "d", Path: "/docs/a.md"}, false},
		{"prefix mismatch", "*", "guides/**", rag.DocRef{Collection: "d", Path: "other/z.md"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := rules(t, nil, config.AccessRule{Collection: tt.collection, Path: tt.path, Read: []string{"g"}})
			_, got := r.Match(tt.ref)
			if got != tt.want {
				t.Errorf("Match = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFirstMatchingRuleWins(t *testing.T) {
	r := rules(t, nil,
		config.AccessRule{Collection: "*", Path: "secret/**", Read: []string{"sec"}, Write: []string{"sec"}},
		config.AccessRule{Collection: "*", Path: "**", Read: []string{"all"}, Write: []string{"ed"}},
	)
	s, ok := r.Match(rag.DocRef{Collection: "d", Path: "secret/a.md"})
	if !ok || s.RuleID != "rule-1" || !slices.Equal(s.Read, []string{"sec"}) {
		t.Errorf("secret stamp = %+v, %v", s, ok)
	}
	s, _ = r.Match(rag.DocRef{Collection: "d", Path: "pub.md"})
	if s.RuleID != "rule-2" || !slices.Equal(s.Write, []string{"ed"}) {
		t.Errorf("public stamp = %+v", s)
	}
}

func TestAuthorizeWrite(t *testing.T) {
	r := rules(t, []string{"root"}, config.AccessRule{Collection: "*", Path: "docs/**", Read: []string{"all"}, Write: []string{"ed"}})
	in, out := rag.DocRef{Collection: "d", Path: "docs/a.md"}, rag.DocRef{Collection: "d", Path: "x.md"}
	tests := []struct {
		name   string
		groups []string
		ref    rag.DocRef
		deny   bool
	}{
		{"writer", []string{"ed"}, in, false},
		{"reader only", []string{"all"}, in, true},
		{"no rule matches", []string{"ed"}, out, true},
		{"admin without rule", []string{"root"}, out, false},
		{"wildcard holder matches any write group", []string{"*"}, in, false},
		{"wildcard holder still needs a matching rule", []string{"*"}, out, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := r.Resolve(LocalPrincipal(config.Principal{Groups: tt.groups}, "default"))
			_, err := r.AuthorizeWrite(p, tt.ref)
			if (err != nil) != tt.deny || (tt.deny && !errors.Is(err, rag.ErrForbidden)) {
				t.Errorf("err = %v, deny = %v", err, tt.deny)
			}
		})
	}
}

func TestHashChangesWithRulesNotAdmins(t *testing.T) {
	rule := config.AccessRule{Collection: "*", Path: "**", Read: []string{"a"}}
	base := rules(t, nil, rule).Hash()
	if rules(t, []string{"x"}, rule).Hash() != base {
		t.Error("admins changed the rules hash")
	}
	changed := rule
	changed.Read = []string{"b"}
	if rules(t, nil, changed).Hash() == base {
		t.Error("changed read groups kept the hash")
	}
}

func TestHashTreatsOmittedAndEmptyGroupsAlike(t *testing.T) {
	omitted := rules(t, nil, config.AccessRule{Collection: "*", Path: "**"}).Hash()
	empty := rules(t, nil, config.AccessRule{Collection: "*", Path: "**", Read: []string{}, Write: []string{}}).Hash()
	if omitted != empty {
		t.Error("omitted and empty group lists hash differently")
	}
}

func TestRemotePrincipalWithLiteralStarGroupIsNotWildcard(t *testing.T) {
	r := rules(t, nil, config.AccessRule{Collection: "*", Path: "**", Read: []string{"team"}, Write: []string{"team"}})
	p := r.Resolve(rag.Principal{TenantID: "default", Groups: []string{"*"}})
	if _, err := r.AuthorizeWrite(p, rag.DocRef{Collection: "d", Path: "a.md"}); !errors.Is(err, rag.ErrForbidden) {
		t.Errorf("literal * group wrote: %v", err)
	}
}

func TestNewRejectsBadGlob(t *testing.T) {
	if _, err := New(config.Access{Rules: []config.AccessRule{{Collection: "[", Path: "**"}}}); err == nil {
		t.Error("bad collection glob accepted")
	}
}

func TestDefaultLocalPrincipalCanWriteWhatRulesStamp(t *testing.T) {
	r := rules(t, nil, config.AccessRule{Collection: "*", Path: "**", Read: []string{"team"}, Write: []string{"team"}})
	p := r.Resolve(LocalPrincipal(config.Default().Local.Principal, "default"))
	if _, err := r.AuthorizeWrite(p, rag.DocRef{Collection: "d", Path: "a.md"}); err != nil {
		t.Errorf("default local principal denied: %v", err)
	}
}

func TestAllGroupsOnlyFromLocalPrincipal(t *testing.T) {
	r := rules(t, []string{"root"})
	if got := r.Resolve(rag.Principal{Subject: "x", Groups: []string{rag.WildcardGroup}}); got.AllGroups || got.BypassACL() {
		t.Errorf("Resolve granted AllGroups to a literal * group: %+v", got)
	}
	tests := []struct {
		name   string
		groups []string
		want   bool
	}{
		{"wildcard among groups", []string{"*", "x"}, true},
		{"no wildcard", []string{"x"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := LocalPrincipal(config.Principal{Subject: "local", Groups: tc.groups}, "default")
			if p.AllGroups != tc.want {
				t.Errorf("AllGroups = %v, want %v", p.AllGroups, tc.want)
			}
			if got := r.Resolve(p); got.AllGroups != tc.want {
				t.Errorf("Resolve changed AllGroups to %v", got.AllGroups)
			}
		})
	}
}

func TestSetTenantRulesAndGlobalFallback(t *testing.T) {
	own := config.Access{Admins: []string{"ta"}, Rules: []config.AccessRule{{Collection: "*", Path: "**", Read: []string{"t"}, Write: []string{"t"}}}}
	global := config.Access{Admins: []string{"ga"}, Rules: []config.AccessRule{{Collection: "*", Path: "**", Read: []string{"g"}, Write: []string{"g"}}}}
	s, err := NewSet(global, []config.TenantConfig{
		{Name: "a", Groups: []string{"x"}, Access: own},
		{Name: "b", Groups: []string{"y"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := rag.DocRef{Collection: "c", Path: "p.md"}
	if st, _ := s.For("a").Match(ref); st.Read[0] != "t" {
		t.Fatalf("tenant a stamp = %+v, want its own rules", st)
	}
	for _, tn := range []rag.TenantID{"b", "default", "unknown"} {
		if st, _ := s.For(tn).Match(ref); st.Read[0] != "g" {
			t.Fatalf("tenant %s stamp = %+v, want the global rules", tn, st)
		}
	}
	if s.For("b").Hash() != s.For("default").Hash() || s.For("a").Hash() == s.For("b").Hash() {
		t.Fatal("hashes: want b == global and a distinct")
	}
	if !s.For("a").Resolve(rag.Principal{Groups: []string{"ta"}}).Admin || s.For("a").Resolve(rag.Principal{Groups: []string{"ga"}}).Admin {
		t.Fatal("tenant a admins must be its own, not the global ones")
	}
}

func TestNewSetNamesTenantWithBadGlob(t *testing.T) {
	_, err := NewSet(config.Access{}, []config.TenantConfig{{Name: "a", Access: config.Access{Rules: []config.AccessRule{{Collection: "[", Path: "**"}}}}})
	if err == nil || !strings.Contains(err.Error(), `"a"`) {
		t.Fatalf("err = %v, want tenant name", err)
	}
}
