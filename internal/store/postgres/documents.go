package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

const (
	defaultChangeLimit = 100
	modeRead           = "read"
	modeWrite          = "write"
	statusPending      = "pending"
)

// Read paths below (GetDocument, GetChunk, ListChunks, Changes) filter by
// tenant only. Read-group ACL filtering is deferred to M13 (access rules),
// which adds the document_groups read join in SQL for both stores.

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
		id, version := found.id, found.version
		switch {
		case errors.Is(err, store.ErrNotFound):
			u, err := uuid.NewV7()
			if err != nil {
				return err
			}
			id, version = rag.DocumentID(u.String()), 1
			_, err = tx.ExecContext(ctx, `INSERT INTO documents
				(id, tenant_id, collection_id, path, content_hash, parent_hash, version, origin_instance_id, size_bytes, front_matter, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, $11)`,
				id, p.TenantID, col, w.Ref.Path, w.ContentHash, w.ParentHash, version, w.OriginInstanceID, w.SizeBytes, string(fm), now())
			if err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			version++
			if _, err := tx.ExecContext(ctx, `UPDATE documents SET content_hash = $1, parent_hash = $2, version = $3,
				origin_instance_id = $4, size_bytes = $5, front_matter = $6::jsonb, status = $7, deleted_at = NULL, updated_at = $8
				WHERE tenant_id = $9 AND id = $10`,
				w.ContentHash, w.ParentHash, version, w.OriginInstanceID, w.SizeBytes, string(fm), statusPending, now(), p.TenantID, id); err != nil {
				return err
			}
		}
		if err := dropChunks(ctx, tx, p, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM document_groups WHERE tenant_id = $1 AND document_id = $2", p.TenantID, id); err != nil {
			return err
		}
		for _, set := range []struct {
			mode   string
			groups []string
		}{{modeRead, w.ReadGroups}, {modeWrite, w.WriteGroups}} {
			for _, g := range set.groups {
				if _, err := tx.ExecContext(ctx,
					"INSERT INTO document_groups (tenant_id, document_id, group_name, mode) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING",
					p.TenantID, id, g, set.mode); err != nil {
					return err
				}
			}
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
		if err := addChange(ctx, tx, changeRow{tenant: p.TenantID, collection: col, document: id, version: version, op: rag.ChangeUpsert}); err != nil {
			return err
		}
		doc, err = getDocument(ctx, tx, p, w.Ref)
		return err
	})
	return doc, err
}

type docRow struct {
	id      rag.DocumentID
	version int64
	deleted bool
}

// lookupDoc finds the document row by path; store.ErrNotFound when absent.
func lookupDoc(ctx context.Context, q queryer, p rag.Principal, col rag.CollectionID, ref rag.DocRef) (docRow, error) {
	var d docRow
	err := q.QueryRowContext(ctx,
		"SELECT id, version, deleted_at IS NOT NULL FROM documents WHERE tenant_id = $1 AND collection_id = $2 AND path = $3",
		p.TenantID, col, ref.Path).Scan(&d.id, &d.version, &d.deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return docRow{}, fmt.Errorf("document %s/%s: %w", ref.Collection, ref.Path, store.ErrNotFound)
	}
	return d, err
}

func dropChunks(ctx context.Context, tx *sql.Tx, p rag.Principal, id rag.DocumentID) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM chunks WHERE tenant_id = $1 AND document_id = $2", p.TenantID, id)
	return err
}

type changeRow struct {
	tenant     rag.TenantID
	collection rag.CollectionID
	document   rag.DocumentID
	version    int64
	op         rag.ChangeOp
}

// changesLock serialises change-row inserts until commit, so sequence numbers
// become visible in order and a reader's cursor never skips a late commit.
const changesLock = 0x616e7972_61670001

func addChange(ctx context.Context, tx *sql.Tx, c changeRow) error {
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", int64(changesLock)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		"INSERT INTO changes (tenant_id, collection_id, document_id, version, op) VALUES ($1, $2, $3, $4, $5)",
		c.tenant, c.collection, c.document, c.version, c.op)
	return err
}

// GetDocument returns the document or its tombstone.
func (s *Store) GetDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) (rag.Document, error) {
	return getDocument(ctx, s.db, p, ref)
}

func getDocument(ctx context.Context, q queryer, p rag.Principal, ref rag.DocRef) (rag.Document, error) {
	d := rag.Document{Collection: ref.Collection, Path: ref.Path}
	var fm string
	err := q.QueryRowContext(ctx, `SELECT d.id, d.content_hash, d.parent_hash, d.version, d.origin_instance_id,
		d.size_bytes, d.front_matter::text, d.status, d.deleted_at IS NOT NULL, d.updated_at
		FROM documents d JOIN collections c ON c.tenant_id = d.tenant_id AND c.id = d.collection_id
		WHERE d.tenant_id = $1 AND c.name = $2 AND d.path = $3`, p.TenantID, ref.Collection, ref.Path).
		Scan(&d.ID, &d.ContentHash, &d.ParentHash, &d.Version, &d.OriginInstanceID, &d.SizeBytes, &fm, &d.Status, &d.Deleted, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return rag.Document{}, fmt.Errorf("document %s/%s: %w", ref.Collection, ref.Path, store.ErrNotFound)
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
		case modeRead:
			d.ReadGroups = append(d.ReadGroups, group)
		case modeWrite:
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
		if found.deleted {
			return fmt.Errorf("document %s/%s: %w", ref.Collection, ref.Path, store.ErrNotFound)
		}
		id, version := found.id, found.version+1
		at := now()
		if _, err := tx.ExecContext(ctx, "UPDATE documents SET version = $1, deleted_at = $2, updated_at = $3 WHERE tenant_id = $4 AND id = $5",
			version, at, at, p.TenantID, id); err != nil {
			return err
		}
		if err := dropChunks(ctx, tx, p, id); err != nil {
			return err
		}
		return addChange(ctx, tx, changeRow{tenant: p.TenantID, collection: col, document: id, version: version, op: rag.ChangeDelete})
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
	c, err := scanChunk(s.db.QueryRowContext(ctx, "SELECT "+chunkColumns+" FROM chunks WHERE tenant_id = $1 AND id = $2", p.TenantID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return rag.Chunk{}, fmt.Errorf("chunk %s: %w", id, store.ErrNotFound)
	}
	return c, err
}

// ListChunks returns the chunks of one document in ordinal order.
func (s *Store) ListChunks(ctx context.Context, p rag.Principal, ref rag.DocRef) ([]rag.Chunk, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+chunkColumns+` FROM chunks WHERE tenant_id = $1 AND document_id =
		(SELECT d.id FROM documents d JOIN collections c ON c.tenant_id = d.tenant_id AND c.id = d.collection_id
		 WHERE d.tenant_id = chunks.tenant_id AND c.name = $2 AND d.path = $3) ORDER BY ordinal`, p.TenantID, ref.Collection, ref.Path)
	if err != nil {
		return nil, err
	}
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

// Changes returns the collection's feed entries after the cursor.
func (s *Store) Changes(ctx context.Context, p rag.Principal, collection string, after int64, limit int) ([]rag.Change, error) {
	if limit <= 0 {
		limit = defaultChangeLimit
	}
	col, err := collectionID(ctx, s.db, p, collection)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT seq, document_id, version, op, at FROM changes
		WHERE tenant_id = $1 AND collection_id = $2 AND seq > $3 ORDER BY seq LIMIT $4`, p.TenantID, col, after, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []rag.Change
	for rows.Next() {
		c := rag.Change{Collection: collection}
		if err := rows.Scan(&c.Seq, &c.DocumentID, &c.Version, &c.Op, &c.At); err != nil {
			return nil, err
		}
		c.At = c.At.UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}
