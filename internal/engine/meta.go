package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// FindByMeta page sizes: the default and the most a caller may ask for.
const (
	defaultMetaLimit = 50
	maxMetaLimit     = 200
)

func metaFields(m config.Meta) []rag.MetaField {
	out := make([]rag.MetaField, len(m.Fields))
	for i, f := range m.Fields {
		out[i] = rag.MetaField{Name: f.Name, Description: f.Description, Pattern: f.Pattern, Required: f.Required, Collections: f.Collections}
	}
	return out
}

// MetaFields returns the configured internal_meta definitions.
func (e *Engine) MetaFields(context.Context, rag.Principal) ([]rag.MetaField, error) {
	return slices.Clone(e.fields), nil
}

// SetMeta sets and unsets meta keys of a document the principal may write.
func (e *Engine) SetMeta(ctx context.Context, p rag.Principal, c rag.MetaChange) (rag.Document, error) {
	if _, err := e.rules.For(p.TenantID).AuthorizeWrite(p, c.Ref); err != nil {
		return rag.Document{}, err
	}
	if c.Internal {
		if err := rag.CheckInternalMeta(e.fields, c.Ref, c.Set); err != nil {
			return rag.Document{}, err
		}
	}
	if _, err := e.st.SetMeta(ctx, p, c); err != nil {
		return rag.Document{}, err
	}
	return e.st.GetDocument(ctx, p, c.Ref)
}

// FindByMeta pages the readable documents holding a meta key (and value). The
// cursor is the "collection/path" of the last document of the previous page.
func (e *Engine) FindByMeta(ctx context.Context, p rag.Principal, q rag.MetaQuery) (rag.MetaPage, error) {
	if q.Value != nil && *q.Value == "" {
		return rag.MetaPage{}, fmt.Errorf("meta value is empty: %w", rag.ErrInvalid)
	}
	limit := q.Limit
	if limit < 1 {
		limit = defaultMetaLimit
	}
	limit = min(limit, maxMetaLimit)
	var after rag.DocRef
	if q.Cursor != "" {
		var ok bool
		if after.Collection, after.Path, ok = strings.Cut(q.Cursor, "/"); !ok {
			return rag.MetaPage{}, fmt.Errorf("cursor %q: %w", q.Cursor, rag.ErrInvalid)
		}
	}
	refs, err := e.st.FindByMeta(ctx, p, store.MetaFind{Internal: q.Internal, Key: q.Key, Value: q.Value, After: after, Limit: limit + 1})
	if err != nil {
		return rag.MetaPage{}, err
	}
	var page rag.MetaPage
	if len(refs) > limit {
		refs = refs[:limit]
		last := refs[limit-1]
		page.NextCursor = last.Collection + "/" + last.Path
	}
	page.Documents = make([]rag.Document, 0, len(refs))
	for _, r := range refs {
		d, err := e.st.GetDocument(ctx, p, r)
		if err != nil {
			return rag.MetaPage{}, err
		}
		page.Documents = append(page.Documents, d)
	}
	return page, nil
}

// checkIngestMeta fails before anything is written when the file's meta has a
// bad key or value, or its internal_meta breaks a field definition.
func (e *Engine) checkIngestMeta(ref rag.DocRef, f rag.IngestFile) error {
	for _, set := range []map[string]string{f.Meta, f.InternalMeta} {
		if err := rag.ValidateMetaSet(set); err != nil {
			return fmt.Errorf("%s/%s: %w", ref.Collection, ref.Path, err)
		}
	}
	return rag.CheckInternalMeta(e.fields, ref, f.InternalMeta)
}

// checkIngestMetaCount fails before the content is written when merging the
// file's meta into the stored maps would exceed the key cap, or when a new
// document lacks a required internal_meta field. With warn the missing fields
// are returned as a warning instead of failing.
func (e *Engine) checkIngestMetaCount(ctx context.Context, p rag.Principal, ref rag.DocRef, f rag.IngestFile, warn bool) (string, error) {
	needRequired := len(e.fields) > 0
	if len(f.Meta) == 0 && len(f.InternalMeta) == 0 && !needRequired {
		return "", nil
	}
	d, err := e.st.GetDocument(ctx, p, ref)
	if err != nil && !errors.Is(err, rag.ErrNotFound) {
		return "", err
	}
	for _, m := range []struct{ cur, set map[string]string }{{d.Meta, f.Meta}, {d.InternalMeta, f.InternalMeta}} {
		if _, err := rag.MergeMeta(m.cur, m.set, nil); err != nil {
			return "", fmt.Errorf("%s/%s: %w", ref.Collection, ref.Path, err)
		}
	}
	if err == nil && !d.Deleted {
		return "", nil
	}
	missing := rag.MissingRequired(e.fields, ref.Collection, f.InternalMeta)
	if len(missing) == 0 {
		return "", nil
	}
	err = rag.MissingRequiredError(ref, missing)
	if warn {
		return err.Error(), nil
	}
	return "", err
}

// metaIngested merges the file's meta and internal_meta into the document.
func (e *Engine) metaIngested(ctx context.Context, p rag.Principal, ref rag.DocRef, f rag.IngestFile) error {
	for _, c := range []rag.MetaChange{{Ref: ref, Set: f.Meta}, {Ref: ref, Set: f.InternalMeta, Internal: true}} {
		if len(c.Set) == 0 {
			continue
		}
		if _, err := e.st.SetMeta(ctx, p, c); err != nil {
			return err
		}
	}
	return nil
}
