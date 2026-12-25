# Concepts

**Document.** One markdown file, identified by collection and path. Content is normalised and hashed; ingesting identical content is a no-op, changed content creates a new version. Deleting leaves a tombstone so syncing peers learn about it. Ingest never removes documents: if a file is removed from disk, its document stays until you run `any-rag delete <collection>/<path>`.

**Paragraph (chunk).** Documents are split at block boundaries into paragraph-level units (paragraphs, list items, code blocks, tables, quotes); consecutive short ones under the same heading are merged up to about 64 estimated tokens (never across a heading, never past 256). Each keeps its heading path and line and byte range, which is what search hits cite. Identical text shares one embedding.

**Collection.** A named set of documents bound to one embedder (and a full-text language). Collections are declared in the config under `collections` and created on first use, or managed with `any-rag collections`. Access rules (`access.rules`) match collection and path globs to read and write groups.

**Space.** The embedding space: provider, model, revision, dimensions, prefixes and normalisation, hashed to a key. Vectors from different spaces are never compared, so changing a collection's embedder re-embeds it instead of mixing vectors.

**Job.** Background work in a status-guarded queue (`queued`, `running`, `done`, `failed`, `dead`). Ingesting stores the document as `pending` and queues an `embed_document` job for its collection; the document becomes searchable when it is `ready`. A document with a chunk the embedder cannot take becomes `failed`: it stays in full-text search and is retried when its content or the collection's embedding space changes. Locally, only the commands that wait (`ingest` and `sync import`, `--wait` on by default) run the due jobs inline, and `--wait=false` only queues; `any-rag mcp` and `any-rag ui` also run workers beside them while they are up; `serve` runs workers per `server.roles`. Inspect with `any-rag jobs list`.

**Tenant.** The isolation boundary taken from the token (or `tenancy.default_tenant` locally). Every table row and query is tenant-scoped. Tenants can also be declared in config and granted by token groups ([multitenancy](guides/multitenancy.md)).

**Search.** `methods` pick the ranked lists to fuse: `vector`, `lexical` and `graph` (the linked neighbours of the top hits); all three by default.

**Link and relation.** A document can link to another document of any collection its principal can read, with one relation from a fixed set: `relates_to` (the default), `builds_on`, `derived_from`, `contradicts`, `supersedes`, `see_also`. A link has an origin, `manual` (the link, CLI, MCP and API surfaces) or `ingest` (links carried by an ingest file). Links are idempotent, visible only when both endpoints are readable, kept in backups and synced with their document ([sync guide](guides/sync.md)).

**Graph and map.** The `graph` search method adds the one-hop linked neighbours of the top hits as one more ranked list, and a hit says whether the graph found it (`graph_matched`). `any-rag graph` and `GET /api/v1/graph` return the map of the most linked documents, or the subgraph of a query; the web UI draws both ([web UI](running/web-ui.md)).

**Meta and internal meta.** Every document carries two string maps (at most 64 keys each). `meta` holds free-form public labels, shown on the web document page; `internal_meta` holds keys owned by an integration and is never shown in the web UI. Set them at ingest (`ingest --meta k=v`, `--internal-meta k=v`, the `meta` and `internal_meta` upload fields, the MCP `ingest` arguments) or later with `set_meta` (`PATCH /api/v1/collections/{c}/documents/{path}`, MCP `set_meta`, `any-rag meta set|unset [--internal]`). Setting meta needs a write group on the document.

**Field definitions.** `meta.fields` in the config defines the `internal_meta` keys (name, description, pattern, required, collections). With definitions present, an undefined key or a value that does not fully match its pattern is rejected on every write. A `required` field must be set when a new document is ingested over the API or MCP; the local CLI only warns (`warn_missing`), so a hand-run `any-rag ingest` is never blocked by an integration's keys. Without definitions any valid key is accepted. The definitions are listed by `GET /api/v1/meta/fields`, `any-rag meta fields`, and in the descriptions of the MCP `ingest` and `set_meta` tools and the installed skill ([agents guide](guides/agents.md)). Sync apply does not validate against the local definitions.

**Lookup by meta.** Find the readable documents holding a key, optionally with an exact value: `GET /api/v1/meta/{scope}/{key}[/{value}]` (scope `meta` or `internal`, paged with `cursor` and `limit`), MCP `find_by_meta`, and `any-rag meta find <key> [value] [--internal]`. Results come in byte order of collection and path.

**Meta in sync.** A meta change stamps `meta_updated_at`. Export, import and peer pull carry both maps with that time; the receiver replaces both maps when the incoming time is newer (last writer wins), also when the document content is unchanged ([sync guide](guides/sync.md)).

**Layered config.** The config is merged from several files before loading: the user-level file, then `.any-rag/config.yaml` and `.any-rag/*.config.yaml` from `$HOME` down to the working directory, then `ANY_RAG_DIR`, then `--config`. Items of named lists (collections, access rules, tenants, skills) merge by name and `enabled: false` removes one. `any-rag config show` prints the effective result and lists the merged files on stderr ([configuration reference](reference/config.md)). `./any-rag.yaml` is not discovered.
