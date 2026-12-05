package embed_test

import (
	"testing"

	"github.com/szymonrychu/any-rag/internal/embed"
)

func baseSpace() embed.Space {
	return embed.Space{
		Provider: "openai", Model: "m", Revision: "r1", Dims: 8,
		Normalised: true, DocPrefix: "passage: ", QueryPrefix: "query: ",
	}
}

func TestSpaceKeyIsStable(t *testing.T) {
	a, b := baseSpace().Key(), baseSpace().Key()
	if a != b || len(a) != 64 {
		t.Fatalf("key not stable sha256 hex: %q vs %q", a, b)
	}
}

func TestSpaceKeyChangesWithEveryIdentityField(t *testing.T) {
	base := baseSpace().Key()
	cases := map[string]func(*embed.Space){
		"provider":     func(s *embed.Space) { s.Provider = "local" },
		"model":        func(s *embed.Space) { s.Model = "m2" },
		"revision":     func(s *embed.Space) { s.Revision = "r2" },
		"dims":         func(s *embed.Space) { s.Dims = 16 },
		"normalised":   func(s *embed.Space) { s.Normalised = false },
		"doc prefix":   func(s *embed.Space) { s.DocPrefix = "doc: " },
		"query prefix": func(s *embed.Space) { s.QueryPrefix = "q: " },
		"extra hash":   func(s *embed.Space) { s.ExtraHash = "abc" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := baseSpace()
			mutate(&s)
			if s.Key() == base {
				t.Fatalf("key unchanged when %s changes", name)
			}
		})
	}
}

func TestSpaceKeyFieldBoundariesAreUnambiguous(t *testing.T) {
	a := embed.Space{Provider: "ab", Model: "c"}
	b := embed.Space{Provider: "a", Model: "bc"}
	if a.Key() == b.Key() {
		t.Fatal("shifting a byte between fields must change the key")
	}
}
