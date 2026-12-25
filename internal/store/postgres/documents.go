package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/szymonrychu/any-rag/internal/access"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// readACL is the read-group join on documents aliased d; $n is the admin flag
// and $n+1 the groups as JSON (see withACL). Admins and wildcard-group holders bypass (withACL).
func readACL(n int) string {
	return fmt.Sprintf(`($%d::boolean OR EXISTS (SELECT 1 FROM document_groups g WHERE g.tenant_id = d.tenant_id AND g.document_id = d.id
	AND g.mode = 'read' AND g.group_name IN (SELECT jsonb_array_elements_text($%d::jsonb))))`, n, n+1)
}

// withACL appends the admin flag and group JSON to the leading query arguments.
func withACL(p rag.Principal, lead ...any) ([]any, error) {
	g, err := store.GroupsJSON(p)
	if err != nil {
		return nil, err
	}
	return append(lead, p.BypassACL(), g), nil
}

// checkWrite requires a stamped write group on an existing document.
func checkWrite(ctx context.Context, q queryer, p rag.Principal, id rag.DocumentID) error {
	if p.BypassACL() {
		return nil
	}
	groups, err := store.GroupsJSON(p)
	if err != nil {
		return err
	}
	var w, r bool
	err = q.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM document_groups WHERE tenant_id = $1 AND document_id = $2 AND mode = 'write' AND group_name IN (SELECT jsonb_array_elements_text($3::jsonb))),
		EXISTS (SELECT 1 FROM document_groups WHERE tenant_id = $1 AND document_id = $2 AND mode = 'read' AND group_name IN (SELECT jsonb_array_elements_text($3::jsonb)))`,
		p.TenantID, id, groups).Scan(&w, &r)
	switch {
	case err != nil:
		return err
	case w:
		return nil
	case r:
		return fmt.Errorf("document %s: %w", id, rag.ErrForbidden)
	}
	return fmt.Errorf("document %s: %w", id, rag.ErrNotFound)
}

func insertGroups(ctx context.Context, tx *sql.Tx, p rag.Principal, id rag.DocumentID, read, write []string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM document_groups WHERE tenant_id = $1 AND document_id = $2", p.TenantID, id); err != nil {
		return err
	}
	return store.EachGroup(read, write, func(mode, group string) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO document_groups (tenant_id, document_id, group_name, mode) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING",
			p.TenantID, id, group, mode)
		return err
	})
}

// StaleACL reports whether a document carries a rules hash other than hash.
func (s *Store) StaleACL(ctx context.Context, p rag.Principal, hash string) (bool, error) {
	var stale bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM documents WHERE tenant_id = $1 AND acl_config_hash <> $2)", p.TenantID, hash).Scan(&stale)
	return stale, err
}

// RestampACL rewrites the groups of stale documents in one transaction.
func (s *Store) RestampACL(ctx context.Context, p rag.Principal, hash string, stamp func(rag.DocRef) access.Stamp) (int, error) {
	var n int
	err := s.tx(ctx, func(tx *sql.Tx) error {
		type stale struct {
			id  rag.DocumentID
			ref rag.DocRef
		}
		rows, err := tx.QueryContext(ctx, `SELECT d.id, c.name, d.path FROM documents d
			JOIN collections c ON c.tenant_id = d.tenant_id AND c.id = d.collection_id
			WHERE d.tenant_id = $1 AND d.acl_config_hash <> $2 ORDER BY d.id FOR UPDATE OF d`, p.TenantID, hash)
		if err != nil {
			return err
		}
		var docs []stale
		for rows.Next() {
			var d stale
			if err := rows.Scan(&d.id, &d.ref.Collection, &d.ref.Path); err != nil {
				_ = rows.Close()
				return err
			}
			docs = append(docs, d)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, d := range docs {
			st := stamp(d.ref)
			if err := insertGroups(ctx, tx, p, d.id, st.Read, st.Write); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE documents SET acl_rule_id = $1, acl_config_hash = $2 WHERE tenant_id = $3 AND id = $4",
				st.RuleID, hash, p.TenantID, d.id); err != nil {
				return err
			}
		}
		n = len(docs)
		return nil
	})
	return n, err
}

// PutDocument writes a new document version, its chunks, groups and change row.
func (s *Store) PutDocument(ctx context.Context, p rag.Principal, w store.DocumentWrite) (rag.Document, error) {
	fm := []byte("{}")
	if w.FrontMatter != nil {
		var err error
		if fm, err = json.Marshal(w.FrontMatter); err != nil {
			return rag.Document{}, fmt.Errorf("front matter: %w", err)
		}
	}
	var doc rag.Document
	err := s.tx(ctx, func(tx *sql.Tx) error {
		col, err := collectionID(ctx, tx, p, w.Ref.Collection)
		if err != nil {
			return err
		}
		found, err := lookupDoc(ctx, tx, p, col, w.Ref)
		id, version := found.ID, found.Version
		switch {
		case errors.Is(err, rag.ErrNotFound):
			u, err := uuid.NewV7()
			if err != nil {
				return err
			}
			id, version = rag.DocumentID(u.String()), 1
			_, err = tx.ExecContext(ctx, `INSERT INTO documents
				(id, tenant_id, collection_id, path, content_hash, parent_hash, version, origin_instance_id, size_bytes, content, front_matter, acl_rule_id, acl_config_hash, sync_source, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12, $13, $14, $15)`,
				id, p.TenantID, col, w.Ref.Path, w.ContentHash, w.ParentHash, version, w.OriginInstanceID, w.SizeBytes, w.Content, string(fm), w.ACLRuleID, w.ACLConfigHash, w.SyncSource, now())
			if err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if err := checkWrite(ctx, tx, p, id); err != nil {
				return err
			}
			version++
			if _, err := tx.ExecContext(ctx, `UPDATE documents SET content_hash = $1, parent_hash = $2, version = $3,
				origin_instance_id = $4, size_bytes = $5, content = $6, front_matter = $7::jsonb, acl_rule_id = $8, acl_config_hash = $9,
				sync_source = $10, status = $11, deleted_at = NULL, updated_at = $12
				WHERE tenant_id = $13 AND id = $14`,
				w.ContentHash, w.ParentHash, version, w.OriginInstanceID, w.SizeBytes, w.Content, string(fm), w.ACLRuleID, w.ACLConfigHash,
				w.SyncSource, store.StatusPending, now(), p.TenantID, id); err != nil {
				return err
			}
		}
		if err := dropChunks(ctx, tx, p, id); err != nil {
			return err
		}
		if err := insertGroups(ctx, tx, p, id, w.ReadGroups, w.WriteGroups); err != nil {
			return err
		}
		for _, c := range w.Chunks {
			if _, err := tx.ExecContext(ctx, `INSERT INTO chunks
				(id, tenant_id, document_id, ordinal, kind, chunk_hash, heading_path, text, start_line, end_line, start_byte, end_byte, lang)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
				c.ID, p.TenantID, id, c.Ordinal, c.Kind, c.ChunkHash, c.HeadingPath, c.Text,
				c.StartLine, c.EndLine, c.StartByte, c.EndByte, c.Lang); err != nil {
				return err
			}
		}
		if err := addChange(ctx, tx, store.ChangeRow{Tenant: p.TenantID, Collection: col, Document: id, Version: version, Op: rag.ChangeUpsert,
			ContentHash: w.ContentHash, ParentHash: found.ContentHash}); err != nil {
			return err
		}
		doc, err = loadDocument(ctx, tx, p, w.Ref, false) // the writer sees what it just wrote
		return err
	})
	return doc, err
}

// lookupDoc finds the document row by path; rag.ErrNotFound when absent.
func lookupDoc(ctx context.Context, q queryer, p rag.Principal, col rag.CollectionID, ref rag.DocRef) (store.DocRow, error) {
	var d store.DocRow
	err := q.QueryRowContext(ctx,
		"SELECT id, version, deleted_at IS NOT NULL, content_hash FROM documents WHERE tenant_id = $1 AND collection_id = $2 AND path = $3",
		p.TenantID, col, ref.Path).Scan(&d.ID, &d.Version, &d.Deleted, &d.ContentHash)
	if errors.Is(err, sql.ErrNoRows) {
		return store.DocRow{}, fmt.Errorf("document %s/%s: %w", ref.Collection, ref.Path, rag.ErrNotFound)
	}
	return d, err
}

func dropChunks(ctx context.Context, tx *sql.Tx, p rag.Principal, id rag.DocumentID) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM chunks WHERE tenant_id = $1 AND document_id = $2", p.TenantID, id)
	return err
}

// changesLock namespaces the per-collection advisory lock that serialises
// change-row inserts until commit, so a collection's sequence numbers become
// visible in order and a reader's cursor never skips a late commit (plan 2.9:
// the cursor is per collection, so only same-collection writers must queue).
// Take it last in the transaction: writes to different collections then never
// wait on each other, and a lock held to commit is the final step, so no lock
// ordering cycle can form with the row locks taken before it.
const changesLock = "any-rag changes"

func addChange(ctx context.Context, tx *sql.Tx, c store.ChangeRow) error {
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1 || '/' || $2))",
		changesLock, string(c.Tenant)+"/"+string(c.Collection)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		"INSERT INTO changes (tenant_id, collection_id, document_id, version, op, content_hash, parent_hash) VALUES ($1, $2, $3, $4, $5, $6, $7)",
		c.Tenant, c.Collection, c.Document, c.Version, c.Op, c.ContentHash, c.ParentHash)
	return err
}

// GetDocument returns the document or its tombstone.
func (s *Store) GetDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) (rag.Document, error) {
	return loadDocument(ctx, s.db, p, ref, true)
}

// loadDocument reads a document with its groups; filtered applies the
// principal's read-group join, unfiltered is for internal re-reads only.
func loadDocument(ctx context.Context, q queryer, p rag.Principal, ref rag.DocRef, filtered bool) (rag.Document, error) {
	acl := p
	acl.Admin = acl.Admin || !filtered
	args, err := withACL(acl, p.TenantID, ref.Collection, ref.Path)
	if err != nil {
		return rag.Document{}, err
	}
	d := rag.Document{Collection: ref.Collection, Path: ref.Path}
	var fm, meta, internal string
	var metaAt sql.NullTime
	err = q.QueryRowContext(ctx, `SELECT d.id, d.content_hash, d.parent_hash, d.version, d.origin_instance_id,
		d.size_bytes, d.front_matter::text, d.status, d.deleted_at IS NOT NULL, d.updated_at, d.meta::text, d.internal_meta::text, d.meta_updated_at
		FROM documents d JOIN collections c ON c.tenant_id = d.tenant_id AND c.id = d.collection_id
		WHERE d.tenant_id = $1 AND c.name = $2 AND d.path = $3 AND `+readACL(4), args...).
		Scan(&d.ID, &d.ContentHash, &d.ParentHash, &d.Version, &d.OriginInstanceID, &d.SizeBytes, &fm, &d.Status, &d.Deleted, &d.UpdatedAt, &meta, &internal, &metaAt)
	if errors.Is(err, sql.ErrNoRows) {
		return rag.Document{}, fmt.Errorf("document %s/%s: %w", ref.Collection, ref.Path, rag.ErrNotFound)
	}
	if err != nil {
		return rag.Document{}, err
	}
	if err := json.Unmarshal([]byte(fm), &d.FrontMatter); err != nil {
		return rag.Document{}, fmt.Errorf("front matter: %w", err)
	}
	if len(d.FrontMatter) == 0 {
		d.FrontMatter = nil
	}
	d.UpdatedAt = d.UpdatedAt.UTC()
	if d.Meta, err = store.DecodeMeta(meta); err != nil {
		return rag.Document{}, err
	}
	if d.InternalMeta, err = store.DecodeMeta(internal); err != nil {
		return rag.Document{}, err
	}
	if metaAt.Valid {
		d.MetaUpdatedAt = metaAt.Time.UTC()
	}
	rows, err := q.QueryContext(ctx,
		"SELECT mode, group_name FROM document_groups WHERE tenant_id = $1 AND document_id = $2 ORDER BY group_name", p.TenantID, d.ID)
	if err != nil {
		return rag.Document{}, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var mode, group string
		if err := rows.Scan(&mode, &group); err != nil {
			return rag.Document{}, err
		}
		switch mode {
		case store.ModeRead:
			d.ReadGroups = append(d.ReadGroups, group)
		case store.ModeWrite:
			d.WriteGroups = append(d.WriteGroups, group)
		default:
			return rag.Document{}, fmt.Errorf("document %s/%s: unknown group mode %q", ref.Collection, ref.Path, mode)
		}
	}
	return d, rows.Err()
}

// DeleteDocument tombstones the document and drops its chunks.
func (s *Store) DeleteDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		col, err := collectionID(ctx, tx, p, ref.Collection)
		if err != nil {
			return err
		}
		found, err := lookupDoc(ctx, tx, p, col, ref)
		if err != nil {
			return err
		}
		if found.Deleted {
			return fmt.Errorf("document %s/%s: %w", ref.Collection, ref.Path, rag.ErrNotFound)
		}
		if err := checkWrite(ctx, tx, p, found.ID); err != nil {
			return err
		}
		id, version := found.ID, found.Version+1
		at := now()
		if _, err := tx.ExecContext(ctx, "UPDATE documents SET version = $1, deleted_at = $2, updated_at = $3, meta = '{}', internal_meta = '{}', meta_updated_at = $3 WHERE tenant_id = $4 AND id = $5",
			version, at, at, p.TenantID, id); err != nil {
			return err
		}
		if err := dropChunks(ctx, tx, p, id); err != nil {
			return err
		}
		return addChange(ctx, tx, store.ChangeRow{Tenant: p.TenantID, Collection: col, Document: id, Version: version, Op: rag.ChangeDelete,
			ParentHash: found.ContentHash})
	})
}

const chunkColumns = "id, document_id, ordinal, kind, chunk_hash, heading_path, text, start_line, end_line, start_byte, end_byte, lang"

func scanChunk(sc scanner) (rag.Chunk, error) {
	var c rag.Chunk
	err := sc.Scan(&c.ID, &c.DocumentID, &c.Ordinal, &c.Kind, &c.ChunkHash, &c.HeadingPath, &c.Text,
		&c.StartLine, &c.EndLine, &c.StartByte, &c.EndByte, &c.Lang)
	return c, err
}

// GetChunk returns one chunk of the principal's tenant.
func (s *Store) GetChunk(ctx context.Context, p rag.Principal, id rag.ChunkID) (rag.Chunk, error) {
	args, err := withACL(p, p.TenantID, id)
	if err != nil {
		return rag.Chunk{}, err
	}
	c, err := scanChunk(s.db.QueryRowContext(ctx, "SELECT "+chunkColumns+` FROM chunks WHERE tenant_id = $1 AND id = $2
		AND EXISTS (SELECT 1 FROM documents d WHERE d.tenant_id = chunks.tenant_id AND d.id = chunks.document_id AND `+readACL(3)+")",
		args...))
	if errors.Is(err, sql.ErrNoRows) {
		return rag.Chunk{}, fmt.Errorf("chunk %s: %w", id, rag.ErrNotFound)
	}
	return c, err
}

// listChunksQuery resolves the document by the tenant argument, not by the
// outer chunks row: a correlated subquery runs once per chunk of the tenant.
func listChunksQuery() string {
	return "SELECT " + chunkColumns + ` FROM chunks WHERE tenant_id = $1 AND document_id =
		(SELECT d.id FROM documents d JOIN collections c ON c.tenant_id = d.tenant_id AND c.id = d.collection_id
		 WHERE d.tenant_id = $1 AND c.name = $2 AND d.path = $3 AND ` + readACL(4) + `) ORDER BY ordinal`
}

// ListChunks returns the chunks of one document in ordinal order.
func (s *Store) ListChunks(ctx context.Context, p rag.Principal, ref rag.DocRef) ([]rag.Chunk, error) {
	args, err := withACL(p, p.TenantID, ref.Collection, ref.Path)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, listChunksQuery(), args...)
	if err != nil {
		return nil, err
	}
	return scanChunks(rows)
}

// scanChunks reads and closes the rows of chunkColumns.
func scanChunks(rows *sql.Rows) ([]rag.Chunk, error) {
	defer func() { _ = rows.Close() }()
	var out []rag.Chunk
	for rows.Next() {
		c, err := scanChunk(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetChunks returns the readable ones of the tenant's chunks by id.
func (s *Store) GetChunks(ctx context.Context, p rag.Principal, ids []rag.ChunkID) (map[rag.ChunkID]rag.Chunk, error) {
	js, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	args, err := withACL(p, p.TenantID, string(js))
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+chunkColumns+` FROM chunks WHERE tenant_id = $1 AND id IN (SELECT jsonb_array_elements_text($2::jsonb))
		AND EXISTS (SELECT 1 FROM documents d WHERE d.tenant_id = chunks.tenant_id AND d.id = chunks.document_id AND `+readACL(3)+")",
		args...)
	if err != nil {
		return nil, err
	}
	chunks, err := scanChunks(rows)
	out := make(map[rag.ChunkID]rag.Chunk, len(chunks))
	for _, c := range chunks {
		out[c.ID] = c
	}
	return out, err
}

// ChunksAround returns the readable chunks of the document within n ordinals of ordinal, itself excluded.
func (s *Store) ChunksAround(ctx context.Context, p rag.Principal, doc rag.DocumentID, ordinal, n int) ([]rag.Chunk, error) {
	args, err := withACL(p, p.TenantID, doc, ordinal-n, ordinal+n, ordinal)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+chunkColumns+` FROM chunks WHERE tenant_id = $1 AND document_id = $2
		AND ordinal BETWEEN $3 AND $4 AND ordinal <> $5
		AND EXISTS (SELECT 1 FROM documents d WHERE d.tenant_id = chunks.tenant_id AND d.id = chunks.document_id AND `+readACL(6)+") ORDER BY ordinal", args...)
	if err != nil {
		return nil, err
	}
	return scanChunks(rows)
}

// Changes returns the collection's feed entries after the cursor.
func (s *Store) Changes(ctx context.Context, p rag.Principal, collection string, after int64, limit int, full bool) ([]rag.Change, error) {
	if limit <= 0 {
		limit = store.DefaultChangeLimit
	}
	col, err := collectionID(ctx, s.db, p, collection)
	if err != nil {
		return nil, err
	}
	if err := store.CheckCursor(ctx, s.db, after, full, "SELECT gc_seq FROM collections WHERE tenant_id = $1 AND id = $2", p.TenantID, col); err != nil {
		return nil, err
	}
	args, err := withACL(p, p.TenantID, col, after)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT seq, document_id, version, op, at, content_hash, parent_hash FROM changes
		WHERE tenant_id = $1 AND collection_id = $2 AND seq > $3
		AND EXISTS (SELECT 1 FROM documents d WHERE d.tenant_id = changes.tenant_id AND d.id = changes.document_id AND `+readACL(4)+`)
		ORDER BY seq LIMIT $6`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []rag.Change
	for rows.Next() {
		c := rag.Change{Collection: collection}
		if err := rows.Scan(&c.Seq, &c.DocumentID, &c.Version, &c.Op, &c.At, &c.ContentHash, &c.ParentHash); err != nil {
			return nil, err
		}
		c.At = c.At.UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

// DocumentContent returns the stored Markdown of a live, readable document.
func (s *Store) DocumentContent(ctx context.Context, p rag.Principal, ref rag.DocRef) (string, error) {
	args, err := withACL(p, p.TenantID, ref.Collection, ref.Path)
	if err != nil {
		return "", err
	}
	var content string
	err = s.db.QueryRowContext(ctx, `SELECT d.content FROM documents d
		JOIN collections c ON c.tenant_id = d.tenant_id AND c.id = d.collection_id
		WHERE d.tenant_id = $1 AND c.name = $2 AND d.path = $3 AND d.deleted_at IS NULL AND `+readACL(4), args...).Scan(&content)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("document %s/%s: %w", ref.Collection, ref.Path, rag.ErrNotFound)
	}
	return content, err
}
