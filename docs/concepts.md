# Concepts

**Document.** One markdown file, identified by collection and path. Content is normalised and hashed; ingesting identical content is a no-op, changed content creates a new version. Deleting leaves a tombstone so syncing peers learn about it. Ingest never removes documents: if a file is removed from disk, its document stays until you run `any-rag delete <collection>/<path>`.

**Paragraph (chunk).** Documents are split at block boundaries into paragraph-level units (paragraphs, list items, code blocks, tables, quotes). Each keeps its heading path and line and byte range, which is what search hits cite. Identical text shares one embedding.

**Collection.** A named set of documents bound to one embedder (and a full-text language). Collections are declared in the config under `collections` and created on first use, or managed with `any-rag collections`. Access rules (`access.rules`) match collection and path globs to read and write groups.

**Space.** The embedding space: provider, model, revision, dimensions, prefixes and normalisation, hashed to a key. Vectors from different spaces are never compared, so changing a collection's embedder re-embeds it instead of mixing vectors.

**Job.** Background work in a status-guarded queue (`queued`, `running`, `done`, `failed`, `dead`). Ingesting stores the document as `pending` and queues an `embed_document` job for its collection; the document becomes searchable when it is `ready`. Locally, only the commands that wait (`ingest` and `sync import`, `--wait` on by default) run the due jobs inline, and `--wait=false` only queues; `any-rag mcp` and `any-rag ui` also run workers beside them while they are up; `serve` runs workers per `server.roles`. Inspect with `any-rag jobs list`.

**Tenant.** The isolation boundary taken from the token (or `tenancy.default_tenant` locally). Every table row and query is tenant-scoped.

**Search.** `methods` pick the ranked lists to fuse: `vector`, `lexical` and `graph` (the linked neighbours of the top hits); all three by default.
