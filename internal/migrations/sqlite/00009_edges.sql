-- +goose Up
-- Directed typed links between documents of one tenant (a mind map). An edge
-- is read in both directions but only while both endpoints are live and
-- readable; deleting a document row (collection delete, tombstone GC) removes it.
CREATE TABLE edges (
    tenant_id  TEXT NOT NULL REFERENCES tenants (id),
    from_doc   TEXT NOT NULL,
    to_doc     TEXT NOT NULL,
    relation   TEXT NOT NULL CHECK (relation IN ('relates_to', 'builds_on', 'derived_from', 'contradicts', 'supersedes', 'see_also')),
    origin     TEXT NOT NULL CHECK (origin IN ('manual', 'ingest')),
    created_by TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (tenant_id, from_doc, to_doc, relation),
    CHECK (from_doc <> to_doc),
    FOREIGN KEY (tenant_id, from_doc) REFERENCES documents (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, to_doc) REFERENCES documents (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX edges_to ON edges (tenant_id, to_doc);
