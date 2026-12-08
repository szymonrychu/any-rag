-- +goose Up
-- Out-of-band string maps on a document: meta (user and agent facing) and
-- internal_meta (owned by an integration). They are not part of the content
-- hash. meta_updated_at is the last change of either (NULL when never set),
-- the last-writer-wins time for sync.
ALTER TABLE documents ADD COLUMN meta JSONB NOT NULL DEFAULT '{}';
ALTER TABLE documents ADD COLUMN internal_meta JSONB NOT NULL DEFAULT '{}';
ALTER TABLE documents ADD COLUMN meta_updated_at TIMESTAMPTZ;
