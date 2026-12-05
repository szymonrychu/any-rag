-- +goose Up
CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE instance (
    singleton  INTEGER PRIMARY KEY CHECK (singleton = 1),
    id         TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE tenants (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO tenants (id, name) VALUES ('default', 'default');

CREATE TABLE embedding_spaces (
    id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    space_key    TEXT NOT NULL UNIQUE,
    provider     TEXT NOT NULL,
    model        TEXT NOT NULL,
    revision     TEXT NOT NULL DEFAULT '',
    dims         INTEGER NOT NULL,
    normalised   BOOLEAN NOT NULL DEFAULT TRUE,
    doc_prefix   TEXT NOT NULL DEFAULT '',
    query_prefix TEXT NOT NULL DEFAULT '',
    max_tokens   INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE collections (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants (id),
    name         TEXT NOT NULL,
    space_id     BIGINT NOT NULL REFERENCES embedding_spaces (id),
    fts_language TEXT NOT NULL DEFAULT 'simple',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name),
    UNIQUE (tenant_id, id)
);

CREATE TABLE documents (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL REFERENCES tenants (id),
    collection_id      TEXT NOT NULL,
    path               TEXT NOT NULL,
    content_hash       TEXT NOT NULL,
    parent_hash        TEXT NOT NULL DEFAULT '',
    version            BIGINT NOT NULL DEFAULT 1,
    origin_instance_id TEXT NOT NULL,
    size_bytes         BIGINT NOT NULL DEFAULT 0,
    front_matter       JSONB NOT NULL DEFAULT '{}',
    acl_rule_id        TEXT NOT NULL DEFAULT '',
    acl_config_hash    TEXT NOT NULL DEFAULT '',
    status             TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'ready', 'failed')),
    deleted_at         TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, collection_id, path),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, collection_id) REFERENCES collections (tenant_id, id)
);

CREATE TABLE document_groups (
    tenant_id   TEXT NOT NULL REFERENCES tenants (id),
    document_id TEXT NOT NULL,
    group_name  TEXT NOT NULL,
    mode        TEXT NOT NULL CHECK (mode IN ('read', 'write')),
    PRIMARY KEY (document_id, group_name, mode),
    FOREIGN KEY (tenant_id, document_id) REFERENCES documents (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX document_groups_lookup ON document_groups (tenant_id, group_name, mode, document_id);

CREATE TABLE chunks (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants (id),
    document_id  TEXT NOT NULL,
    ordinal      INTEGER NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('paragraph', 'list_item', 'code', 'table', 'quote')),
    chunk_hash   TEXT NOT NULL,
    heading_path TEXT NOT NULL DEFAULT '',
    text         TEXT NOT NULL,
    start_line   INTEGER NOT NULL,
    end_line     INTEGER NOT NULL,
    start_byte   BIGINT NOT NULL,
    end_byte     BIGINT NOT NULL,
    lang         TEXT NOT NULL DEFAULT '',
    tsv          TSVECTOR GENERATED ALWAYS AS (to_tsvector('simple', text)) STORED,
    UNIQUE (document_id, ordinal),
    FOREIGN KEY (tenant_id, document_id) REFERENCES documents (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX chunks_hash ON chunks (tenant_id, chunk_hash);
CREATE INDEX chunks_tsv ON chunks USING GIN (tsv);

CREATE TABLE embeddings (
    tenant_id  TEXT NOT NULL REFERENCES tenants (id),
    space_id   BIGINT NOT NULL REFERENCES embedding_spaces (id),
    chunk_hash TEXT NOT NULL,
    "window"   INTEGER NOT NULL DEFAULT 0,
    vector     halfvec NOT NULL,
    PRIMARY KEY (tenant_id, space_id, chunk_hash, "window")
);

CREATE TABLE jobs (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants (id),
    kind         TEXT NOT NULL,
    payload      JSONB NOT NULL DEFAULT '{}',
    dedup_key    TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed', 'dead')),
    attempts     INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 5,
    run_after    TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_owner  TEXT NOT NULL DEFAULT '',
    lease_until  TIMESTAMPTZ,
    last_error   TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX jobs_claim ON jobs (run_after) WHERE status = 'queued';
CREATE INDEX jobs_lease ON jobs (lease_until) WHERE status = 'running';
CREATE UNIQUE INDEX jobs_dedup ON jobs (tenant_id, kind, dedup_key)
    WHERE dedup_key <> '' AND status IN ('queued', 'running');

CREATE TABLE changes (
    seq           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id     TEXT NOT NULL REFERENCES tenants (id),
    collection_id TEXT NOT NULL,
    document_id   TEXT NOT NULL,
    version       BIGINT NOT NULL,
    op            TEXT NOT NULL CHECK (op IN ('upsert', 'delete')),
    at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, collection_id) REFERENCES collections (tenant_id, id),
    FOREIGN KEY (tenant_id, document_id) REFERENCES documents (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX changes_feed ON changes (tenant_id, collection_id, seq);

CREATE TABLE sync_peers (
    tenant_id   TEXT NOT NULL REFERENCES tenants (id),
    remote_url  TEXT NOT NULL,
    collection  TEXT NOT NULL,
    pull_cursor BIGINT NOT NULL DEFAULT 0,
    push_cursor BIGINT NOT NULL DEFAULT 0,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, remote_url, collection)
);
