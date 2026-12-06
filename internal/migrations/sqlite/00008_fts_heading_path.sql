-- +goose Up
-- The lexical index also holds the chunk's heading path and its document's
-- path, weighted above the text by bm25 in lexical.go. The document path is not
-- a chunks column, so the table is contentless (contentless_delete lets the
-- triggers delete by rowid) instead of an external-content table on chunks.
DROP TRIGGER chunks_fts_ai;
DROP TRIGGER chunks_fts_ad;
DROP TRIGGER chunks_fts_au;
DROP TABLE chunks_fts;
CREATE VIRTUAL TABLE chunks_fts USING fts5 (text, heading, path, content = '', contentless_delete = 1);
INSERT INTO chunks_fts (rowid, text, heading, path)
    SELECT c.seq, c.text, c.heading_path, d.path FROM chunks c
    JOIN documents d ON d.tenant_id = c.tenant_id AND d.id = c.document_id;
-- +goose StatementBegin
CREATE TRIGGER chunks_fts_ai AFTER INSERT ON chunks BEGIN
    INSERT INTO chunks_fts (rowid, text, heading, path)
        SELECT new.seq, new.text, new.heading_path, path FROM documents WHERE tenant_id = new.tenant_id AND id = new.document_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER chunks_fts_ad AFTER DELETE ON chunks BEGIN
    DELETE FROM chunks_fts WHERE rowid = old.seq;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER chunks_fts_au AFTER UPDATE ON chunks BEGIN
    DELETE FROM chunks_fts WHERE rowid = old.seq;
    INSERT INTO chunks_fts (rowid, text, heading, path)
        SELECT new.seq, new.text, new.heading_path, path FROM documents WHERE tenant_id = new.tenant_id AND id = new.document_id;
END;
-- +goose StatementEnd
