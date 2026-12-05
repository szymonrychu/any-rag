-- +goose Up
-- The collection a job works on ('' for tenant jobs such as restamp_acl and
-- gc_tombstones): non-admins see only jobs of collections they can read.
ALTER TABLE jobs ADD COLUMN collection TEXT NOT NULL DEFAULT '';
UPDATE jobs SET collection = COALESCE(json_extract(payload, '$.collection'), '')
    WHERE kind IN ('embed_document', 'reembed_collection');
