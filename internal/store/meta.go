package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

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

// Meta stores the meta and internal_meta maps of documents.
type Meta interface {
	// SetMeta applies the change (rag.MergeMeta rules) to a live document the
	// principal may write (rag.ErrNotFound when unreadable, rag.ErrForbidden
	// when readable only) and reports whether anything changed. A change
	// stamps meta_updated_at and appends a changes row (same version and hash),
	// so pullers see the document again; an identical map writes nothing.
	SetMeta(ctx context.Context, p rag.Principal, c rag.MetaChange) (bool, error)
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

// SetMeta implements Meta.
func (m *MetaSQL) SetMeta(ctx context.Context, p rag.Principal, c rag.MetaChange) (changed bool, err error) {
	if err := rag.ValidateMetaChange(c.Set, c.Unset); err != nil {
		return false, err
	}
	col := metaColumn(c.Internal)
	groups, err := GroupsJSON(p)
	if err != nil {
		return false, err
	}
	find := `SELECT d.id, d.collection_id, d.version, d.content_hash, ` + m.d.Text(col) + `, ` + acl("d", "write") + `, ` + acl("d", "read") + `
		FROM documents d JOIN collections c ON c.tenant_id = d.tenant_id AND c.id = d.collection_id
		WHERE d.tenant_id = ? AND c.name = ? AND d.path = ? AND d.deleted_at IS NULL` + m.d.Lock
	err = withTx(ctx, m.rw, func(tx *sql.Tx) error {
		var r graphDocRow
		var cur string
		err := tx.QueryRowContext(ctx, m.d.Rewrite(find), p.BypassACL(), groups, p.BypassACL(), groups, p.TenantID, c.Ref.Collection, c.Ref.Path).
			Scan(&r.id, &r.collection, &r.version, &r.hash, &cur, &r.write, &r.read)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !r.read {
			return fmt.Errorf("document %s/%s: %w", c.Ref.Collection, c.Ref.Path, rag.ErrNotFound)
		}
		if err != nil {
			return err
		}
		if !r.write {
			return fmt.Errorf("document %s/%s: %w", c.Ref.Collection, c.Ref.Path, rag.ErrForbidden)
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
