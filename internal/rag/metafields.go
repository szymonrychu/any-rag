package rag

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// MetaField defines one internal_meta key: what it holds, the pattern its
// value must fully match, whether a new document must carry it and the
// collections (globs; all when empty) it applies to.
type MetaField struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Pattern     string   `json:"pattern,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Collections []string `json:"collections,omitempty"`
}

// AppliesTo reports whether the field is defined for the collection.
func (f MetaField) AppliesTo(collection string) bool {
	if len(f.Collections) == 0 {
		return true
	}
	return slices.ContainsFunc(f.Collections, func(g string) bool {
		ok, _ := path.Match(g, collection)
		return ok
	})
}

// MatchValue reports whether v fully matches the field's pattern (any value
// when there is none).
func (f MetaField) MatchValue(v string) bool {
	if f.Pattern == "" {
		return true
	}
	re, err := regexp.Compile(`^(?:` + f.Pattern + `)$`)
	return err == nil && re.MatchString(v)
}

// MetaFieldError is a write breaking a field definition. It is ErrInvalid; its
// message holds only the document path, caller-supplied keys and the
// configured definitions (names, descriptions, patterns), so the API may show
// it to the caller.
type MetaFieldError struct{ Msg string }

func (e *MetaFieldError) Error() string { return e.Msg }

// Is makes a MetaFieldError match ErrInvalid.
func (e *MetaFieldError) Is(target error) bool { return target == ErrInvalid }

// MissingRequiredError is the error of a new document lacking required fields.
func MissingRequiredError(ref DocRef, missing []string) error {
	return &MetaFieldError{Msg: fmt.Sprintf("%s/%s: missing required internal_meta: %s", ref.Collection, ref.Path, strings.Join(missing, ", "))}
}

// CheckInternalMeta checks set against the definitions that apply to the
// collection: an undefined key or a value not matching its pattern is
// ErrInvalid. Without any definition nothing is checked.
func CheckInternalMeta(fields []MetaField, ref DocRef, set map[string]string) error {
	if len(fields) == 0 {
		return nil
	}
	for _, k := range sortedKeys(set) {
		i := slices.IndexFunc(fields, func(f MetaField) bool { return f.Name == k && f.AppliesTo(ref.Collection) })
		if i < 0 {
			return &MetaFieldError{Msg: fmt.Sprintf("%s/%s: internal_meta key %q is not defined for this collection; defined: %s", ref.Collection, ref.Path, k, strings.Join(definedNames(fields, ref.Collection), ", "))}
		}
		if !fields[i].MatchValue(set[k]) {
			return &MetaFieldError{Msg: fmt.Sprintf("%s/%s: internal_meta %q value does not match pattern %q (%s)", ref.Collection, ref.Path, k, fields[i].Pattern, fields[i].Description)}
		}
	}
	return nil
}

func definedNames(fields []MetaField, collection string) []string {
	var out []string
	for _, f := range fields {
		if f.AppliesTo(collection) {
			out = append(out, f.Name)
		}
	}
	return out
}

// MissingRequired lists the required fields of the collection that set lacks.
func MissingRequired(fields []MetaField, collection string, set map[string]string) []string {
	var out []string
	for _, f := range fields {
		if _, ok := set[f.Name]; f.Required && f.AppliesTo(collection) && !ok {
			out = append(out, f.Name)
		}
	}
	return out
}

// DescribeMetaFields renders the definitions for tool and CLI help, one per
// line ("" without any).
func DescribeMetaFields(fields []MetaField) string {
	var b strings.Builder
	for _, f := range fields {
		b.WriteString("- " + f.Name)
		var attrs []string
		if f.Required {
			attrs = append(attrs, "required")
		}
		if f.Pattern != "" {
			attrs = append(attrs, "pattern "+f.Pattern)
		}
		if len(f.Collections) > 0 {
			attrs = append(attrs, "collections "+strings.Join(f.Collections, ","))
		}
		if len(attrs) > 0 {
			b.WriteString(" (" + strings.Join(attrs, "; ") + ")")
		}
		if f.Description != "" {
			b.WriteString(": " + f.Description)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
