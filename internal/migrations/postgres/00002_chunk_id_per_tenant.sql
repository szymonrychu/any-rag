-- +goose Up
-- Chunk ids are supplied by the ingest path, so two tenants may use the same id.
ALTER TABLE chunks DROP CONSTRAINT chunks_pkey;
ALTER TABLE chunks ADD PRIMARY KEY (tenant_id, id);
