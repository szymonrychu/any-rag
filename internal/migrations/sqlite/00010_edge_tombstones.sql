-- +goose Up
-- Unlink tombstones an edge instead of deleting it, so sync can carry the
-- removal; reads skip tombstoned edges and Link revives one. updated_at is
-- the last state change (link, revive, unlink): sync applies an edge only
-- when it is newer (last writer wins).
ALTER TABLE edges ADD COLUMN deleted_at TEXT;
ALTER TABLE edges ADD COLUMN updated_at TEXT NOT NULL DEFAULT '';
UPDATE edges SET updated_at = created_at;
