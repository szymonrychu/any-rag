-- +goose Up
-- Unlink tombstones an edge instead of deleting it, so sync can carry the
-- removal; reads skip tombstoned edges and Link revives one.
ALTER TABLE edges ADD COLUMN deleted_at TIMESTAMPTZ;
