-- +goose Up
-- The bytes of the chunk text a vector stands for; 0,0 means the whole chunk.
ALTER TABLE embeddings ADD COLUMN start_byte INTEGER NOT NULL DEFAULT 0;
ALTER TABLE embeddings ADD COLUMN end_byte INTEGER NOT NULL DEFAULT 0;
-- Texts refused for their length can now be cut: try every failed document once more.
UPDATE documents SET status = 'pending' WHERE status = 'failed' AND deleted_at IS NULL;
