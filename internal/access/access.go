// Package access evaluates the configured access rules: first match wins,
// globs on collection and path, read and write group lists, admin groups.
package access

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// Stamp is what the matching rule writes onto a document.
type Stamp struct {
	RuleID string
	Read   []string
	Write  []string
}

// Rules is the compiled, immutable rule set.
type Rules struct {
	admins []string
	rules  []config.AccessRule
	hash   string
}

// New validates the globs and computes the rules hash. The hash covers the
// rules only: admins bypass at check time and are never stamped.
func New(c config.Access) (*Rules, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	// Omitted (nil) and empty group lists are the same rule: hash a canonical form.
	canon := slices.Clone(c.Rules)
	for i := range canon {
		canon[i].Read = append([]string{}, canon[i].Read...)
		canon[i].Write = append([]string{}, canon[i].Write...)
	}
	b, err := json.Marshal(canon)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	return &Rules{admins: c.Admins, rules: c.Rules, hash: hex.EncodeToString(sum[:])}, nil
}

// Hash identifies the rule set; documents carry it as acl_config_hash.
func (r *Rules) Hash() string { return r.hash }

// LocalPrincipal builds the identity of local commands from config, the only
// place that grants AllGroups (when the configured groups hold "*").
func LocalPrincipal(c config.Principal, tenant rag.TenantID) rag.Principal {
	return rag.Principal{Subject: c.Subject, TenantID: tenant, Groups: c.Groups, AllGroups: slices.Contains(c.Groups, rag.WildcardGroup)}
}

// Resolve returns p with Admin set from the admin groups.
func (r *Rules) Resolve(p rag.Principal) rag.Principal {
	p.Admin = p.Admin || slices.ContainsFunc(p.Groups, func(g string) bool { return slices.Contains(r.admins, g) })
	return p
}

// Match returns the stamp of the first rule matching ref.
func (r *Rules) Match(ref rag.DocRef) (Stamp, bool) {
	for i, rule := range r.rules {
		if ok, _ := path.Match(rule.Collection, ref.Collection); ok && globMatch(strings.Split(rule.Path, "/"), strings.Split(ref.Path, "/")) {
			return Stamp{RuleID: fmt.Sprintf("rule-%d", i+1), Read: rule.Read, Write: rule.Write}, true
		}
	}
	return Stamp{}, false
}

// AuthorizeWrite returns the stamp to apply when p may write ref: p is an
// admin or holds one of the matching rule's write groups. No matching rule
// denies everyone but admins.
func (r *Rules) AuthorizeWrite(p rag.Principal, ref rag.DocRef) (Stamp, error) {
	s, ok := r.Match(ref)
	if p.Admin {
		return s, nil
	}
	if !ok || (!p.AllGroups && !slices.ContainsFunc(p.Groups, func(g string) bool { return slices.Contains(s.Write, g) })) {
		return Stamp{}, fmt.Errorf("write %s/%s: %w", ref.Collection, ref.Path, rag.ErrForbidden)
	}
	return s, nil
}

// globMatch matches path segments; a "**" segment matches zero or more.
func globMatch(pat, segs []string) bool {
	if len(pat) == 0 {
		return len(segs) == 0
	}
	if pat[0] == "**" {
		for i := 0; i <= len(segs); i++ {
			if globMatch(pat[1:], segs[i:]) {
				return true
			}
		}
		return false
	}
	if len(segs) == 0 || segs[0] == "" { // only ** crosses an empty segment
		return false
	}
	if ok, _ := path.Match(pat[0], segs[0]); !ok {
		return false
	}
	return globMatch(pat[1:], segs[1:])
}

// Set holds the global rules and one rule set per declared tenant.
type Set struct {
	global  *Rules
	tenants map[rag.TenantID]*Rules
}

// NewSet compiles the global access block and each tenant's own. A tenant
// whose block is empty (no admins, no rules) uses the global rules.
func NewSet(global config.Access, tenants []config.TenantConfig) (*Set, error) {
	g, err := New(global)
	if err != nil {
		return nil, err
	}
	s := &Set{global: g, tenants: map[rag.TenantID]*Rules{}}
	for _, t := range tenants {
		if len(t.Access.Admins) == 0 && len(t.Access.Rules) == 0 {
			continue
		}
		r, err := New(t.Access)
		if err != nil {
			return nil, fmt.Errorf("tenancy.tenants %q: %w", t.Name, err)
		}
		s.tenants[rag.TenantID(t.Name)] = r
	}
	return s, nil
}

// For returns the rules of a tenant: its own block, else the global one.
func (s *Set) For(t rag.TenantID) *Rules {
	if r, ok := s.tenants[t]; ok {
		return r
	}
	return s.global
}

// Global returns the global rules.
func (s *Set) Global() *Rules { return s.global }
