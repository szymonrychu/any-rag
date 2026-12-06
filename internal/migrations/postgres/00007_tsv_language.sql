-- +goose NO TRANSACTION
-- +goose Up
-- tsv becomes a plain column a trigger writes in the collection's fts_language:
-- heading path and document path weighted A, text D, so one GIN index serves
-- every language. fts_language is set only when a collection is created, so
-- no other write can make a stored tsv stale. Existing rows are rewritten in
-- committed batches, so a big tenant is not one long transaction.
ALTER TABLE chunks ALTER COLUMN tsv DROP EXPRESSION IF EXISTS;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION chunks_tsv() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    lang regconfig;
    doc_path text;
BEGIN
    SELECT col.fts_language::regconfig, d.path INTO lang, doc_path FROM documents d
        JOIN collections col ON col.tenant_id = d.tenant_id AND col.id = d.collection_id
        WHERE d.tenant_id = NEW.tenant_id AND d.id = NEW.document_id;
    NEW.tsv := setweight(to_tsvector(lang, NEW.heading_path || ' ' || translate(doc_path, '/._-', '    ')), 'A')
        || setweight(to_tsvector(lang, NEW.text), 'D');
    RETURN NEW;
END $$;
-- +goose StatementEnd
DROP TRIGGER IF EXISTS chunks_tsv ON chunks;
CREATE TRIGGER chunks_tsv BEFORE INSERT OR UPDATE OF text, heading_path, document_id ON chunks FOR EACH ROW EXECUTE FUNCTION chunks_tsv();
-- +goose StatementBegin
DO $$
DECLARE
    last_tenant text := '';
    last_id text := '';
BEGIN
    LOOP
        WITH batch AS (SELECT tenant_id, id FROM chunks WHERE (tenant_id, id) > (last_tenant, last_id)
                ORDER BY tenant_id, id LIMIT 5000),
            done AS (UPDATE chunks c SET text = c.text FROM batch b WHERE c.tenant_id = b.tenant_id AND c.id = b.id
                RETURNING c.tenant_id, c.id)
        SELECT tenant_id, id INTO last_tenant, last_id FROM done ORDER BY tenant_id DESC, id DESC LIMIT 1;
        EXIT WHEN NOT FOUND;
        COMMIT;
    END LOOP;
END $$;
-- +goose StatementEnd
