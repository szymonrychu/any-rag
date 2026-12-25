package rag

import (
	"fmt"
	"maps"
	"regexp"
)

// Limits of a document's meta map (each of meta and internal_meta).
const (
	MetaMaxKeys       = 64
	MetaMaxKeyLen     = 64
	MetaMaxValueBytes = 2048
)

var metaKey = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)

// ValidMetaKey reports whether k is 1 to 64 characters of a-z, 0-9, _, . or -.
func ValidMetaKey(k string) bool { return metaKey.MatchString(k) }

// MetaChange sets and unsets keys of a document's meta (user and agent facing)
// or, with Internal, internal_meta (owned by an integration). Unset applies
// before Set.
type MetaChange struct {
	Ref      DocRef            `json:"ref"`
	Set      map[string]string `json:"set,omitempty"`
	Unset    []string          `json:"unset,omitempty"`
	Internal bool              `json:"internal,omitempty"`
}

// MetaQuery lists the readable live documents holding a meta key (and, when
// Value is set, that exact value), ordered by collection and path.
type MetaQuery struct {
	Internal bool    `json:"internal,omitempty"`
	Key      string  `json:"key"`
	Value    *string `json:"value,omitempty"`
	// Cursor is the NextCursor of the previous page ("" for the first).
	Cursor string `json:"cursor,omitempty"`
	// Limit is the page size (below 1: 50, at most 200).
	Limit int `json:"limit,omitempty"`
	// Brief tells a remote service that only the BriefPage form is wanted.
	Brief bool `json:"brief,omitempty"`
}

// MetaPage is one page of FindByMeta; NextCursor is empty on the last page.
type MetaPage struct {
	Documents  []Document `json:"documents"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

// ValidateMetaSet checks the keys and values of a set; ErrInvalid otherwise.
func ValidateMetaSet(set map[string]string) error {
	for k, v := range set {
		if !ValidMetaKey(k) {
			return errMetaKey(k)
		}
		if len(v) > MetaMaxValueBytes {
			return fmt.Errorf("meta value of %q is %d bytes, at most %d: %w", k, len(v), MetaMaxValueBytes, ErrInvalid)
		}
	}
	return nil
}

func errMetaKey(k string) error {
	return fmt.Errorf("meta key %q must be 1-%d characters of a-z, 0-9, _, . or -: %w", k, MetaMaxKeyLen, ErrInvalid)
}

// ValidateMetaChange checks the set (keys and values) and the unset keys;
// ErrInvalid otherwise. It does not check the key count of the merged map.
func ValidateMetaChange(set map[string]string, unset []string) error {
	if err := ValidateMetaSet(set); err != nil {
		return err
	}
	for _, k := range unset {
		if !ValidMetaKey(k) {
			return errMetaKey(k)
		}
	}
	return nil
}

// MergeMeta returns cur without the unset keys and with set applied (cur is
// not modified); ErrInvalid for a bad key or value or more than MetaMaxKeys keys.
func MergeMeta(cur, set map[string]string, unset []string) (map[string]string, error) {
	if err := ValidateMetaChange(set, unset); err != nil {
		return nil, err
	}
	out := maps.Clone(cur)
	if out == nil {
		out = map[string]string{}
	}
	for _, k := range unset {
		delete(out, k)
	}
	maps.Copy(out, set)
	if len(out) > MetaMaxKeys {
		return nil, fmt.Errorf("meta would hold %d keys, at most %d: %w", len(out), MetaMaxKeys, ErrInvalid)
	}
	return out, nil
}
