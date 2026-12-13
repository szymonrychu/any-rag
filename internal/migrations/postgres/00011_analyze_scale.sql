-- +goose Up
-- Large ingests add whole tenants at once; the default 10 percent threshold
-- leaves a new tenant out of the planner statistics (not in the most common
-- values) until much later, which made the embed finalizer pick a plan that
-- walked every tenant chunk per candidate document. Re-analyse at 1 percent.
ALTER TABLE chunks SET (autovacuum_analyze_scale_factor = 0.01);
ALTER TABLE embeddings SET (autovacuum_analyze_scale_factor = 0.01);
ALTER TABLE documents SET (autovacuum_analyze_scale_factor = 0.01);
