-- +goose Up
-- Chunk ids are supplied by the ingest path, so two tenants may use the same id:
-- uniqueness becomes (tenant_id, id). SQLite cannot drop an inline UNIQUE, so the
-- table is rebuilt keeping seq (the FTS rowid) and the triggers.
CREATE TABLE chunks_new (
    seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    id           TEXT NOT NULL,
    tenant_id    TEXT NOT NULL REFERENCES tenants (id),
    document_id  TEXT NOT NULL,
    ordinal      INTEGER NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('paragraph', 'list_item', 'code', 'table', 'quote')),
    chunk_hash   TEXT NOT NULL,
    heading_path TEXT NOT NULL DEFAULT '',
    text         TEXT NOT NULL,
    start_line   INTEGER NOT NULL,
    end_line     INTEGER NOT NULL,
    start_byte   INTEGER NOT NULL,
    end_byte     INTEGER NOT NULL,
    lang         TEXT NOT NULL DEFAULT '',
    UNIQUE (tenant_id, id),
    UNIQUE (document_id, ordinal),
    FOREIGN KEY (tenant_id, document_id) REFERENCES documents (tenant_id, id) ON DELETE CASCADE
);
INSERT INTO chunks_new (seq, id, tenant_id, document_id, ordinal, kind, chunk_hash, heading_path, text,
                        start_line, end_line, start_byte, end_byte, lang)
    SELECT seq, id, tenant_id, document_id, ordinal, kind, chunk_hash, heading_path, text,
           start_line, end_line, start_byte, end_byte, lang FROM chunks;
DROP TABLE chunks;
ALTER TABLE chunks_new RENAME TO chunks;
CREATE INDEX chunks_hash ON chunks (tenant_id, chunk_hash);
-- +goose StatementBegin
CREATE TRIGGER chunks_fts_ai AFTER INSERT ON chunks BEGIN
    INSERT INTO chunks_fts (rowid, text) VALUES (new.seq, new.text);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER chunks_fts_ad AFTER DELETE ON chunks BEGIN
    INSERT INTO chunks_fts (chunks_fts, rowid, text) VALUES ('delete', old.seq, old.text);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER chunks_fts_au AFTER UPDATE ON chunks BEGIN
    INSERT INTO chunks_fts (chunks_fts, rowid, text) VALUES ('delete', old.seq, old.text);
    INSERT INTO chunks_fts (rowid, text) VALUES (new.seq, new.text);
END;
-- +goose StatementEnd
