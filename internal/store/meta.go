package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// MetaFind asks for the live readable documents holding Key (and Value, when
// set) in meta or internal_meta, ordered by collection and path, after After
// (the zero ref: from the start), at most Limit.
type MetaFind struct {
	Internal bool
	Key      string
	Value    *string
	After    rag.DocRef
	Limit    int
}

// MetaApply is the meta state a sync sender holds for a document: both maps
// whole, and the time of its last change of either.
type MetaApply struct {
	Ref          rag.DocRef
	Meta         map[string]string
	InternalMeta map[string]string
	At           time.Time
}

// Meta stores the meta and internal_meta maps of documents.
type Meta interface {
	// SetMeta applies the change (rag.MergeMeta rules) to a live document the
	// principal may write (rag.ErrNotFound when unreadable, rag.ErrForbidden
	// when readable only) and reports whether anything changed. A change
	// stamps meta_updated_at and appends a changes row (same version and hash),
	// so pullers see the document again; an identical map writes nothing.
	SetMeta(ctx context.Context, p rag.Principal, c rag.MetaChange) (bool, error)
	// ApplyMeta replaces both maps of a live document the principal may write
	// with a sync sender's and stamps the sender's time, only when that is
	// newer than the document's own meta_updated_at (last writer wins; a tie
	// or a zero time keeps the local state). It reports whether the document
	// changed and appends a changes row when it did; a dry run writes nothing.
	ApplyMeta(ctx context.Context, p rag.Principal, a MetaApply, dryRun bool) (bool, error)
	// FindByMeta returns refs in the order of MetaFind.
	FindByMeta(ctx context.Context, p rag.Principal, f MetaFind) ([]rag.DocRef, error)
}

// MetaDialect holds what differs between the dialects for Meta. Statements
// use the placeholders and tokens of GraphDialect.
type MetaDialect struct {
	Rewrite   func(string) string
	AddChange func(ctx context.Context, tx *sql.Tx, c ChangeRow) error
	// Text is the SQL expression reading the JSON column col (of alias d) as text.
	Text func(col string) string
	// Get is the SQL expression reading a key of the JSON column col (of
	// alias d) as text, NULL when absent; it takes one argument, KeyArg(key).
	Get    func(col string) string
	KeyArg func(key string) string
	// Lock is appended to the document lookup of SetMeta to lock the document
	// row for the transaction (postgres: FOR UPDATE OF d; sqlite: empty, its
	// write transaction is already exclusive).
	Lock string
	// Collate is put after a text column of FindByMeta's ordering and keyset
	// comparison so every dialect sorts by bytes (postgres: COLLATE "C").
	Collate string
}

// MetaSQL implements Meta over database/sql for both stores.
type MetaSQL struct {
	rw, ro *sql.DB
	d      MetaDialect
}

var _ Meta = (*MetaSQL)(nil)

// NewMeta builds the Meta over rw (writes) and ro (reads; may be rw).
func NewMeta(rw, ro *sql.DB, d MetaDialect) *MetaSQL { return &MetaSQL{rw: rw, ro: ro, d: d} }

func metaColumn(internal bool) string {
	if internal {
		return "internal_meta"
	}
	return "meta"
}

// metaDoc is a locked live document with both meta maps as JSON text.
type metaDoc struct {
	graphDocRow
	meta, internal string
}

// lockDoc finds the live document of ref that p may write, locked for the
// transaction, with its meta maps as text: rag.ErrNotFound when it is
// unreadable, rag.ErrForbidden when readable only.
func (m *MetaSQL) lockDoc(ctx context.Context, tx *sql.Tx, p rag.Principal, ref rag.DocRef) (metaDoc, error) {
	groups, err := GroupsJSON(p)
	if err != nil {
		return metaDoc{}, err
	}
	find := `SELECT d.id, d.collection_id, d.version, d.content_hash, ` + m.d.Text("meta") + `, ` + m.d.Text("internal_meta") + `, ` + acl("d", "write") + `, ` + acl("d", "read") + `
		FROM documents d JOIN collections c ON c.tenant_id = d.tenant_id AND c.id = d.collection_id
		WHERE d.tenant_id = ? AND c.name = ? AND d.path = ? AND d.deleted_at IS NULL` + m.d.Lock
	var r metaDoc
	err = tx.QueryRowContext(ctx, m.d.Rewrite(find), p.BypassACL(), groups, p.BypassACL(), groups, p.TenantID, ref.Collection, ref.Path).
		Scan(&r.id, &r.collection, &r.version, &r.hash, &r.meta, &r.internal, &r.write, &r.read)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !r.read {
		return r, fmt.Errorf("document %s/%s: %w", ref.Collection, ref.Path, rag.ErrNotFound)
	}
	if err != nil {
		return r, err
	}
	if !r.write {
		return r, fmt.Errorf("document %s/%s: %w", ref.Collection, ref.Path, rag.ErrForbidden)
	}
	return r, nil
}

// SetMeta implements Meta.
func (m *MetaSQL) SetMeta(ctx context.Context, p rag.Principal, c rag.MetaChange) (changed bool, err error) {
	if err := rag.ValidateMetaChange(c.Set, c.Unset); err != nil {
		return false, err
	}
	col := metaColumn(c.Internal)
	err = withTx(ctx, m.rw, func(tx *sql.Tx) error {
		r, err := m.lockDoc(ctx, tx, p, c.Ref)
		if err != nil {
			return err
		}
		cur := r.meta
		if c.Internal {
			cur = r.internal
		}
		var old map[string]string
		if err := json.Unmarshal([]byte(cur), &old); err != nil {
			return fmt.Errorf("%s of %s/%s: %w", col, c.Ref.Collection, c.Ref.Path, err)
		}
		merged, err := rag.MergeMeta(old, c.Set, c.Unset)
		if err != nil {
			return err
		}
		if maps.Equal(old, merged) {
			return nil
		}
		b, err := json.Marshal(merged)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, m.d.Rewrite(`UPDATE documents SET `+col+` = {json}, meta_updated_at = {now} WHERE tenant_id = ? AND id = ?`),
			string(b), p.TenantID, r.id); err != nil {
			return err
		}
		changed = true
		return m.d.AddChange(ctx, tx, ChangeRow{Tenant: p.TenantID, Collection: r.collection, Document: r.id, Version: r.version,
			Op: rag.ChangeUpsert, ContentHash: r.hash, ParentHash: r.hash})
	})
	return changed, err
}

// ApplyMeta implements Meta.
func (m *MetaSQL) ApplyMeta(ctx context.Context, p rag.Principal, a MetaApply, dryRun bool) (changed bool, err error) {
	if a.At.IsZero() {
		return false, nil
	}
	var enc [2]string
	for i, set := range []map[string]string{a.Meta, a.InternalMeta} {
		if err := rag.ValidateMetaSet(set); err != nil {
			return false, err
		}
		if len(set) > rag.MetaMaxKeys {
			return false, fmt.Errorf("meta holds %d keys, at most %d: %w", len(set), rag.MetaMaxKeys, rag.ErrInvalid)
		}
		if set == nil {
			set = map[string]string{}
		}
		b, err := json.Marshal(set)
		if err != nil {
			return false, err
		}
		enc[i] = string(b)
	}
	at := a.At.UTC().Truncate(time.Millisecond).Format(TimeLayout)
	err = withTx(ctx, m.rw, func(tx *sql.Tx) error {
		r, err := m.lockDoc(ctx, tx, p, a.Ref)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, m.d.Rewrite(`UPDATE documents SET meta = {json}, internal_meta = {json}, meta_updated_at = {ts}
			WHERE tenant_id = ? AND id = ? AND (meta_updated_at IS NULL OR meta_updated_at < {ts})`),
			enc[0], enc[1], at, p.TenantID, r.id, at)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		changed = true
		if dryRun {
			return errDryRun
		}
		return m.d.AddChange(ctx, tx, ChangeRow{Tenant: p.TenantID, Collection: r.collection, Document: r.id, Version: r.version,
			Op: rag.ChangeUpsert, ContentHash: r.hash, ParentHash: r.hash})
	})
	return changed, err
}

// FindByMeta implements Meta.
func (m *MetaSQL) FindByMeta(ctx context.Context, p rag.Principal, f MetaFind) ([]rag.DocRef, error) {
	if !rag.ValidMetaKey(f.Key) {
		return nil, fmt.Errorf("meta key %q: %w", f.Key, rag.ErrInvalid)
	}
	groups, err := GroupsJSON(p)
	if err != nil {
		return nil, err
	}
	get := m.d.Get(metaColumn(f.Internal))
	q := `SELECT c.name, d.path FROM documents d JOIN collections c ON c.tenant_id = d.tenant_id AND c.id = d.collection_id
		WHERE d.tenant_id = ? AND d.deleted_at IS NULL AND ` + acl("d", "read") + ` AND ` + get + ` IS NOT NULL`
	args := []any{p.TenantID, p.BypassACL(), groups, m.d.KeyArg(f.Key)}
	if f.Value != nil {
		q += ` AND ` + get + ` = ?`
		args = append(args, m.d.KeyArg(f.Key), *f.Value)
	}
	if f.After != (rag.DocRef{}) {
		q += ` AND (c.name ` + m.d.Collate + ` > ? OR c.name = ? AND d.path ` + m.d.Collate + ` > ?)`
		args = append(args, f.After.Collection, f.After.Collection, f.After.Path)
	}
	q += ` ORDER BY c.name ` + m.d.Collate + `, d.path ` + m.d.Collate
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	rows, err := m.ro.QueryContext(ctx, m.d.Rewrite(q), args...)
	if err != nil {
		return nil, fmt.Errorf("find by meta: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []rag.DocRef
	for rows.Next() {
		var r rag.DocRef
		if err := rows.Scan(&r.Collection, &r.Path); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DecodeMeta reads a meta column holding a JSON object; an empty map is nil.
func DecodeMeta(s string) (map[string]string, error) {
	var m map[string]string
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, fmt.Errorf("meta: %w", err)
	}
	if len(m) == 0 {
		return nil, nil
	}
	return m, nil
}
