-- +goose Up
-- The vec0 table of each embedding space keys its rows by embeddings.id, so the
-- id must survive VACUUM: an explicit INTEGER PRIMARY KEY instead of the
-- implicit rowid of a table with a composite key.
CREATE TABLE embeddings_new (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id  TEXT NOT NULL REFERENCES tenants (id),
    space_id   INTEGER NOT NULL REFERENCES embedding_spaces (id),
    chunk_hash TEXT NOT NULL,
    window     INTEGER NOT NULL DEFAULT 0,
    vector     BLOB NOT NULL,
    UNIQUE (tenant_id, space_id, chunk_hash, window)
);
INSERT INTO embeddings_new (tenant_id, space_id, chunk_hash, window, vector)
    SELECT tenant_id, space_id, chunk_hash, window, vector FROM embeddings;
DROP TABLE embeddings;
ALTER TABLE embeddings_new RENAME TO embeddings;
