-- +goose Up
-- The normalised Markdown of the current version, so sync bundles carry the document.
ALTER TABLE documents ADD COLUMN content TEXT NOT NULL DEFAULT '';
