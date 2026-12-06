-- +goose Up
-- The subject that enqueued a job ('' for the system): a submitter always
-- sees its own jobs, even of a collection it may write but not read. Dedup
-- coalesces per submitter, so one submitter's error never reaches another.
ALTER TABLE jobs ADD COLUMN submitter TEXT NOT NULL DEFAULT '';
DROP INDEX jobs_dedup;
CREATE UNIQUE INDEX jobs_dedup ON jobs (tenant_id, kind, submitter, dedup_key)
    WHERE dedup_key <> '' AND status IN ('queued', 'running');
CREATE INDEX jobs_collection ON jobs (tenant_id, collection);
CREATE INDEX jobs_submitter ON jobs (tenant_id, submitter);
