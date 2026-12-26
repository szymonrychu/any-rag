# Changelog

## Unreleased

## v0.28.1 - 2026-12-26

### Changed

- Go 1.27.5 and go-jose 4.1.9.

## v0.28.0 - 2026-12-26

### Added

- `search.timeout` (default 10s): vector and lexical search run at once, the methods that finish return their hits and the note names the others; a search where none finished answers 503 with `Retry-After`.
- `search.max_per_caller` (default 3): a caller over it waits up to `search.timeout`, then gets 429 with `Retry-After`.
- `database.max_connections` (default 8) and `database.acquire_timeout` (default 5s) for the Postgres pool.

## v0.27.0 - 2026-12-26

### Breaking

- MCP `search`: `text` is the matching part; new `part`, `parts`; `start_line`, `end_line` are those of the part; `context` holds neighbouring parts, each with `part`; `truncated`, `include_content` and `document_content` are gone (a call with `include_content` is an error); hits and links that do not fit one answer are left out and counted in `note`.
- MCP `get_document`: new inputs `part` and `cursor`; with content the answer holds as many parts as fit and `part`, `last_part`, `parts`, `next_part`, `next_cursor`, `note`, `base_hash`.
- REST: `context` entries next to a long chunk are now parts.
- MCP `get_chunk`: new `part`, `last_part`, `parts`; a chunk over the limit stops at a part and names the next.
- MCP `ingest`: new input `base_hash`. It refuses to overwrite a document that does not fit one answer unless it was read from part 1 to its last part, following `next_cursor`.

### Added

- Documents have numbered parts; a search hit names the part that matched, and brief hits carry `part` and `parts`.
- REST: `part` on a hit, part numbers on a chunk and a brief hit, `?parts=true` on a document.
- A hit in the web page opens the document at the part that matched.

### Changed

- Similar documents are compared by their best pair of parts instead of the mean vector; the default floor is 0.52 (was 0.5).
- A backup restores only into the version that wrote it (schema 13).

### Fixed

- A text the embedder refuses for its length is embedded in smaller windows; failed documents are tried again after the upgrade.
- A query over the embedder's limit is cut for vector search and noted, not failed.

## v0.26.0 - 2026-12-25

### Added

- `embedders.<name>.batch_chars`: openai embedders limit a request by characters too (default 24000).
- `brief` (default false) on the MCP tools `search` and `find_by_meta`, the HTTP API (`brief` in the search body, `?brief=true` on the meta route) and the CLI (`search --brief`, `meta find --brief`): a search hit is only id, collection, path, score, heading_path and snippet, a document only collection, path, title and status.

### Changed

- ci: the macOS tests run only on workflow_dispatch or on a pull request labelled `ci-macos`, so a missing macOS runner no longer blocks merges and releases.

### Fixed

- `search` answers with lexical results and a note (`note` over MCP, `X-Any-Rag-Note` over HTTP, stderr in the CLI) naming the cause, instead of `internal error`, when the embedding provider is unavailable (transport error, timeout, 429 or 5xx) and no methods were chosen or `lexical` is one of them. Query embedding gives up after 15 seconds instead of 2 minutes per attempt.
- Postgres: listing the chunks of a document looks it up once instead of once per chunk of the tenant, so graphs with similar documents load again.
- An embed job no longer stops at a batch the embedder cannot take: after a dropped or refused connection, a timeout, 400, 413, 422 or 5xx it waits (about 5 minutes at most) for the embedder to answer a small probe and halves the batch. A chunk that fails again while no other document is being embedded marks its documents `failed`, the job embeds the rest and ends `failed` with the cause. While the probe fails too, or the embedder does not take an ordinary text after chunks failed with no success between, they are not marked and the job is retried.
- Ingest or sync of identical content tries a `failed` document again.

## v0.25.1 - 2026-12-25

### Fixed

- go-sdk 1.9.1: MCP tools accept integer arguments written as `3.0` or `1e2`.

## v0.25.0 - 2026-12-25

### Added

- MCP at `/t/<tenant>/mcp`: the tenant in the address works like the `X-Any-Rag-Tenant` header, for clients that cannot send one (claude.ai connectors).

## v0.24.0 - 2026-12-20

### Fixed

- A rules change during a rolling update no longer leaves documents on the old read/write groups until the next restart: service mode re-checks every minute and re-queues the ACL restamp when the old pod's worker swallowed it.

## v0.23.0 - 2026-12-20

### Added

- Tenancy follows the any-agents projects feed: console projects become live tenants without a restart. Chart: feed token and service account.

## v0.22.0 - 2026-12-20

### Changed

- Config collections are created in every declared tenant at startup, not only the local principal's tenant.

## v0.21.0 - 2026-12-20

### Added

- The /graph map has a Fullscreen toggle: a window-filling overlay that keeps the toolbar, legend and info panel, refits the graph, and leaves on the button or Escape.

## v0.20.0 - 2026-12-19

### Added

- E-paper mode for colour e-ink screens: black text on white, six-colour accents, 2px borders, no motion or shadows, light only. It replaces the `prefers-contrast: more` styling and also turns on with `?theme=epaper`, kept in the browser (`any.theme.v1`) until `?theme=standard`.

## v0.19.0 - 2026-12-19

### Security

- Keycloak logout now ends access: the CLI login no longer requests `offline_access`, the protected resource metadata and the 401 `WWW-Authenticate` scope no longer advertise it (an offline token survives logout), and the bearer verifier rejects tokens whose `typ` claim is not `Bearer` (an ID token is not an access token).

## v0.18.0

### Added

- `GET /views/document/{collection}/{path...}` returns `write_groups` next to `read_groups`.
- The document page draws each ```mermaid fence as a diagram under the fence, in the browser; the Markdown source view stays unchanged.

### Fixed

- CI: the browser density check runs the CLI with `HOME` and `XDG_CONFIG_HOME` set to its temp directory and without `ANY_RAG_*` variables, so a local run never reads the user config or reaches a live instance.

## v0.17.0

### Added

- View endpoints on a second listener, `views.listen` (default `127.0.0.1:8081`, checked like `server.listen`), behind the same bearer authentication and tenant header as `/api/v1`: `GET /views/graph`, `POST /views/search`, `GET /views/document/{collection}/{path...}` and `GET /views/graph-style` return render-ready JSON built by the same code as the web pages. The chart names the port `views` (`service.viewsPort`, 8081) and the ingress does not route it.

## v0.16.0

### Added

- `GET /api/v1/tenants` lists the tenants the caller is granted and `tenancy.default_tenant` when it is one of them, without the `X-Any-Rag-Tenant` header the other routes need.

## v0.15.0 - 2026-12-19

The web UI is restyled to material-you-compact.

### Changed

- Web UI: restyled to material-you-compact. Compact space, shape and type tokens, one 600px breakpoint, tables scrolling in their own box and inputs of at least 16px on a phone, so no page overflows at 360px. Colours are static Material 3 roles from the seed `#1F6F78` (light, dark, high contrast), fonts are Google Sans Flex and Google Sans Code replacing Inter and JetBrains Mono, and `/static` assets carry a content hash in the URL so a deploy is never held back by the hour of caching. Search hits keep their snippets and are exempt from the 72px row height.
- CI: a `browser` job and `mise run test:browser` check the pages at 360, 768 and 1280px in chromium (no overflow, row height, input size, no console or CSP errors), and `mise run lint` runs `scripts/check-design.sh` (no hex outside the colour block, no px font sizes).
- Docs: the any-sdd guide describes the per-card and per-task documents, ids and links, all `sdd_kind` values and meta keys, archive and stale removal, and that search hits carry no meta.

## v0.14.0 - 2026-12-16

The web UI login and the CLI login now last as long as the identity provider says, and a long-running client keeps working.

### Added

- Web UI: the session is a row in the database (table `ui_sessions`), sealed under `ui.session_key`; the cookie is only a random handle. Tokens are refreshed on use, one replica at a time, so how long a login lasts is decided by the identity provider (its SSO session and idle times) and there is no session lifetime setting. A group removed at the identity provider stops working within one token lifetime. Any number of groups fits. When the identity provider cannot be reached the session is kept and the answer is a 503 page with `Retry-After`. Logout revokes the refresh token and ends the session at the identity provider. Everybody signs in once after the upgrade. `ui_sessions` is left out of backups and exports, so a backup made by v0.13.0 is refused by v0.14.0 (restore it with v0.13.0, then upgrade).
- Web UI: a POST whose session has ended answers 401, and one whose renewal fails answers 503, with a `no-store` page that says nothing was saved and, for the collection upload, to choose the file again. Nothing posted is echoed and the body is not read. htmx requests show the page too, and every 401, 403 or 503 page answered to htmx replaces the body.
- Web UI: a login in several tenants that has not chosen one (and has no default among them) gets a page with a button per tenant on GET instead of a 403. The choice is kept across a new sign-in of the same person.
- CLI: the cached login is used per request, refreshed under a lock file so several processes share one refresh token. `any-rag logout` revokes the token at the identity provider. `any-rag mcp` starts without a valid login, answers `login required: run 'any-rag login'` and picks up a new login without a restart (the server instructions are sent once when a client connects, so they stay empty until the next start, and a refused static `remote.token` no longer stops the start).
- API: a refused bearer token gets `WWW-Authenticate` with `error="invalid_token"`; a request without a token gets the plain challenge.
- CLI: `any-rag login --device` sends a PKCE (S256) challenge with the device authorization request and the verifier with the token request.

## v0.13.0 - 2026-12-13

Semantic neighbour edges, document preview in the graph and a realm-style tenant picker.

### Added

- `Similar` on the service, `POST /api/v1/graph/similar` and the remote client: semantic neighbour pairs among up to 200 given documents, by the cosine of each document's mean chunk vector within one embedding space (k per document default 3, at most 10; min default 0.5).
- Web UI graph: semantic neighbour edges in their own color (toggle "semantic links", `similar=0` on `/graph/data` leaves them out; they pull more loosely in the layout); the details panel shows links, semantic neighbours sorted by score, meta and a Markdown preview (`/graph/preview`, first 8 KiB) and pans the focused node clear of the panel.

### Changed

- Web UI: the tenant picker sits at the top of the sidebar, Keycloak-realm style, and switches on selection (`/static/app.js`; the Switch button is the no-script fallback).

## v0.12.0 - 2026-12-13

Web UI: related documents on results and the document page, and a readable graph view.

### Changed

- Web UI graph: fcose force layout (vendored layout-base 2.0.1, cose-base 2.2.0, cytoscape-fcose 2.2.0, MIT) with connected components packed and unlinked documents tiled; nodes colored by collection (or top folder in a single collection) with a legend that toggles groups; short file-name labels shown by link rank and zoom at a constant screen size, full path on hover; edge labels only on hover or focus; click focuses a node's neighbourhood with a details panel, double-click opens it; toolbar with collection and map size (50, 100, 200), node find, all labels, hide unlinked, fit and re-layout. `/graph/data` nodes carry `collection` and `path`, and `label` is the file name without the Markdown extension.

### Added

- Web UI shows related documents: each search result card lists the documents linked to its document (relation, direction, other collection, ingest-made links marked; first 4 shown, the rest under "more"), and the document page has a Related panel split into "This document links to" and "Linked from". Every entry opens that document, so the knowledge pool can be browsed by clicking through.
- Document page meta values link to a new `/meta?key=&value=` page listing the readable documents sharing that label (for example the same parent or map).

## v0.11.0 - 2026-12-13

Web UI redesign: sidebar layout, search result cards and a document source view.

### Changed

- Web UI redesign: sidebar shell (Search, Collections, Graph, Jobs), compact layout that fills the window, light and dark themes, bundled Inter and JetBrains Mono fonts (SIL OFL, served from `/static/fonts`, CSP `font-src 'self'`). Search shows method pills and result cards with collection, heading path, score and via line; status badges on documents and jobs.
- Document page shows the full Markdown source with line numbers next to a details, meta and front matter rail; the matched chunk's lines are marked and a search result opens the page at them (`#hit`).

## v0.10.2 - 2026-12-13

Scope advertisement: Claude Desktop and claude.ai request only scopes the OIDC client has.

### Fixed

- Protected resource metadata (root and `/mcp`) lists `scopes_supported` (`openid profile email offline_access`), and a 401 `WWW-Authenticate` carries `scope="openid profile email offline_access"` (API, MCP and UI), so MCP connectors no longer request realm scopes the client lacks and fail with `invalid_scope`.

## v0.10.1 - 2026-12-13

Embed finalizer plan fix: documents of a new tenant become ready in seconds instead of hours on Postgres.

### Fixed

- Postgres embed finalizer (S-369, T-1553): the UPDATE that marks documents ready no longer filters chunks by tenant, so a tenant missing from the planner statistics (new or under-represented) no longer makes it probe every tenant chunk and embedding per candidate document (a 256-hash batch took 20-35 minutes). Migration 00011 sets `autovacuum_analyze_scale_factor = 0.01` on chunks, embeddings and documents so statistics follow large ingests. SQLite is unchanged.

## v0.10.0 - 2026-12-12

Default tenant among several: clients that cannot send `X-Any-Rag-Tenant`, such as Claude Desktop MCP connectors, work for users granted several tenants.

### Added

- With `tenancy.tenants`, `tenancy.default_tenant` picks the tenant when the caller's groups grant several and none is selected (no `X-Any-Rag-Tenant` header or web UI choice), if it is one of the granted tenants; otherwise the request is still 403. An explicit selection still wins, and the default never grants a tenant the groups do not.

### Changed

- A deployment that declares a tenant named like `tenancy.default_tenant` (default `default`) alongside others now selects it, instead of answering 403, when a caller is granted several and sends no `X-Any-Rag-Tenant`.

## v0.9.0 - 2026-12-12

MCP custom connectors, short-chunk merging and chart migrate: /mcp advertises protected resource metadata whose resource is the /mcp URL, as Claude custom connectors require (S-365); short chunks of one heading section merge before embedding; the chart runs `any-rag migrate` in an initContainer on Postgres.

### Added

- MCP resource metadata (S-365): `GET /.well-known/oauth-protected-resource/mcp` (RFC 9728 path-suffixed) serves the root document with `resource` set to `<server.public_url>/mcp`.
- Chart: with `database.driver: postgres`, `any-rag migrate` runs in an initContainer before the server (`migrate.enabled`, default true), as in the any-sdd chart. The checkout chart's appVersion moves from 0.2.0 to 0.8.0 (the initContainer needs an image with `migrate`, 0.7.0 or later).

### Changed

- The `/mcp` 401 `WWW-Authenticate` header names `<server.public_url>/.well-known/oauth-protected-resource/mcp` (S-365). The API and web UI 401s and the root metadata document are unchanged.
- Short chunks merge: consecutive chunks of one heading section are joined until they reach 64 estimated tokens (cap 256), so one-line paragraphs and single list items no longer embed alone. A merged chunk cites the line and byte range from its first to its last part. Applies to documents ingested or changed after upgrading; unchanged documents keep their chunks until their content changes.

## v0.8.0 - 2026-12-10

Whole documents (S-334): reads can return the full markdown, not only metadata and paragraphs.

### Added

- `get_document` content option (S-334): MCP `get_document` input `content`, HTTP `GET /api/v1/collections/{c}/documents/{path}?content=true` and `any-rag get <collection>/<path> --content` return the stored markdown in `content` (read access as before; default off).
- Search `include_content` (S-334): MCP `search` and `POST /api/v1/search` add the full markdown of each hit document once, on its first hit, in `document_content` (default off).

## v0.7.0 - 2026-12-09

any-sdd integration (S-296): the `migrate` command and the guide for receiving any-sdd specs.

### Added

- `any-rag migrate` (S-296): migrates the configured local database and exits, for init containers and CI; startup migration is unchanged. Refused when `remote.url` is set.

### Docs

- Guide for receiving any-sdd specs (S-296): the `sdd` collection, the write access rule, tenant, the pushed paths and meta, and searching with `meta find sdd_spec`.

## v0.6.0 - 2026-12-08

Node meta, field definitions, skills and layered config (S-272). Breaking: `./any-rag.yaml` is no longer discovered.

### Added

- Layered config discovery (S-272): the user-level file, then every `.any-rag/config.yaml` plus `.any-rag/*.config.yaml` (alphabetical) from `$HOME` down to the working directory, then the `.any-rag` directory in `ANY_RAG_DIR` (warns on stderr when it holds nothing), then `--config` or `ANY_RAG_CONFIG`, merge before the single load. Lists of maps with a string `name` (collections, access rules, tenants) merge by name; `enabled: false` removes an item. `config show` lists the merged files on stderr; decode errors name them. `access.rules[].name` is new and optional.
- Document meta (S-272): per-document `meta` and `internal_meta` string maps (at most 64 keys), set at ingest or with SetMeta, and FindByMeta paging documents by key and value in byte order of collection and path. A meta change stamps `meta_updated_at` and reaches pullers. On Postgres SetMeta locks the document row.
- Meta sync (S-272): export, import and peer pull carry `meta`, `internal_meta` and `meta_updated_at`; the receiver replaces both maps when the incoming time is newer (last writer wins), also when the content is unchanged.
- Meta over HTTP (S-272): `PATCH /api/v1/collections/{c}/documents/{path}` sets and unsets meta (or internal_meta), `GET /api/v1/meta/{scope}/{key}[/{value}]` (scope `meta` or `internal`) pages documents by key and value with `cursor` and `limit`; multipart ingest takes `meta` and `internal_meta` `key=value` fields. The remote client implements SetMeta and FindByMeta.
- Meta on the other surfaces (S-272): MCP gains `set_meta` and `find_by_meta`, and `ingest` takes `meta` and `internal_meta`. CLI: `any-rag meta set|unset|find`, `ingest --meta/--internal-meta`, `get` prints both maps. The web document page shows public meta only.
- Meta field definitions (S-272): `meta.fields` (name, description, pattern, required, collections) defines the internal_meta keys; an undefined key or a pattern mismatch is rejected on every write, a new document missing a required field is rejected over the API and MCP and only warned about by local `ingest`. `GET /api/v1/meta/fields`, `any-rag meta fields`, `Service.MetaFields`, and MCP `ingest` and `set_meta` descriptions list the definitions. Sync apply does not validate against local definitions.
- Skills (S-272): an embedded any-rag skill, `skills` config (items merged by name across layers, a same-named item overrides the built-in body, `enabled: false` disables, a bare `{name: any-rag, enabled: true}` re-enables), `any-rag skills show|install`, and MCP server instructions rendered from the enabled skills (`skills.instructions: false` turns them off); see the [agents guide](docs/guides/agents.md).

### Changed

- Breaking: `./any-rag.yaml` is no longer discovered; move it to `./.any-rag/config.yaml`.

## v0.5.0 - 2026-12-07

Multitenancy (S-270): tenants declared in config, per-tenant access, explicit selection and a per-tenant local store ([guide](docs/guides/multitenancy.md)).

### Added

- Local tenant: `--tenant` and `ANY_RAG_TENANT` (the variable wins over the flag) set the tenant of the local principal; everything else stays user-level config. With the sqlite driver the store is then `<data_dir>/tenants/<tenant>.db` (directory mode 0700), so tenants never share a file; unset keeps `any-rag.db`. An invalid name is a config error (exit 78). `whoami` also prints the local `database` file. In remote client mode the tenant is sent as `X-Any-Rag-Tenant` on every request (selection only; the server validates it).
- `tenancy.tenants` in the config: tenants declared in config, each with groups and an optional access block.
- Access rules are per tenant: a tenant in `tenancy.tenants` with its own `access` block uses it for admins, write checks, stamping and the ACL restamp (hash compared per tenant, so changing one tenant restamps only that tenant); an empty block uses the global `access`.
- With `tenancy.tenants` set, `/api`, `/mcp` and the web UI map the caller's groups (after `groups_prefix` and `groups_map`) to the tenants they grant: one grant is that tenant; several need the `X-Any-Rag-Tenant` request header naming one of them; no grant, no selection among several, or a selection that is not granted is 403. Without tenants the header is ignored.
- The web UI shows a tenant picker (`POST /auth/tenant`, CSRF-checked) when the signed-in user's groups grant several tenants. The choice is kept in a sealed cookie for the rest of the session and selects the tenant of every UI request; a choice the user is no longer granted is 403. Users with one tenant, and setups without `tenancy.tenants`, see no change.

## v0.4.0 - 2026-12-06

Typed links between documents (S-250): a fixed relation set, a graph search method, a graph map in every surface and links in sync.

### Changed

- Breaking: search `mode` (hybrid, vector, lexical) is replaced by `methods` (any of vector, lexical, graph; empty means all) in the API, MCP `search`, `rag.SearchRequest`, `search --methods` and `eval --methods`. Values are +-joined sets and eval report keys likewise; `hybrid` is now `vector+lexical`; the `mode` metric label is `methods`. There is no alias for `mode`.
- Breaking: sync Format is 2 (the links record). Format 1 streams are rejected at the manifest, and an older binary refuses a format 2 stream there too.
- Search hits carry their `links` and `graph_matched`; `graph` adds the one-hop linked neighbours of the top hits as one more ranked list. The web search page has a checkbox per method; a search with none ticked searches all three.

### Added

- Web UI: `/graph` map of the most linked documents (cytoscape.js 3.35.0 vendored under `internal/web/static`, drawn by `graph.js`, CSP unchanged), `/graph?q=...` subgraph of a search, a `via` line on each result (vector, lexical, or graph with relation and seed) and a show-as-graph link.
- rag.Service gains Link, Unlink, Links and Graph (engine and remote client); ingest files may carry links to existing documents, created with origin ingest.
- Store: an `edges` table (migrations sqlite 00009 and 00010, postgres 00008 and 00009) and `store.Graph` (`Link`, `Unlink`, `Edges`, `SyncEdges`, `GraphMap`) for typed document links in the fixed relation set `rag.Relation` (`relates_to`, `builds_on`, `derived_from`, `contradicts`, `supersedes`, `see_also`); edges follow read access of both endpoints and are included in backups. Unlink tombstones the edge (`deleted_at`, hidden from every read but sync) and a later link revives it; `updated_at` records each link, revive and unlink; a link change appends a changes row for both endpoints.
- Surfaces for links: HTTP `POST/DELETE /api/v1/links`, `GET /api/v1/collections/{c}/links/{path}`, `GET /api/v1/graph`, upload fields `link` and `relation`; MCP tools `link`, `unlink`, `links`, `graph` and `links` on `ingest`; CLI `link`, `unlink`, `links`, `graph` and `ingest --link --relation`.
- Sync: a `links` record after each live document carries every edge touching it in both directions whose endpoints the sender may read, with from, to, relation, origin, updated_at and a deleted flag for unlinked edges. After the last record apply, for documents applied or unchanged in the stream, links each live edge (origin kept) and unlinks each deleted one when it is newer than the edge here (last writer wins by updated_at to the millisecond, stored as sent so relays keep the original time; on a tie the unlink wins), both endpoints are live here, neither endpoint's document record in the stream was a conflict or forbidden, and the applying principal may link (write on the source, read on the target); an entry that does not touch its record's own document is skipped; an edge with an endpoint missing here is left to the other endpoint's record, so links and unlinks propagate on push and pull across pages and on bundle import across collections.

## v0.3.0 - 2026-12-06

Search quality round (S-254): wider candidate pool, lexical OR fallback, multi-query fusion, context expansion, larger embedding windows and an eval harness.

### Added

- `any-rag eval -f cases.jsonl --collection C` scores search per mode and query type (Recall@5/10/20, MRR@10, p50/p95 latency, no-answer count) against gold line spans, with a paired bootstrap `--compare`; `mise run eval` runs the committed fixture (`testdata/eval/docs.jsonl`), `mise run eval:baseline` rewrites the baseline under `docs/eval/`.

### Changed
- Search accepts `queries` (extra phrasings; HTTP JSON field and MCP array): every query runs the same retrieval and all ranked lists fuse in one RRF. Hits carry `similarity` (best cosine over the vector lists) and `lexical_matched`. The MCP `search` output drops the snippet and internal ids and caps each text at 4000 bytes on a UTF-8 boundary; fetch a whole document with `get_document`.
- Search accepts `context` (0 to 3, `--context` on the CLI): each hit lists the neighbouring chunks of its document with their own line ranges. The MCP `search` tool defaults to 1, HTTP and CLI to 0. Hits are loaded with one `GetChunks` query instead of one query per hit.

- Embedding windows: openai embedders default `max_tokens` to 8000, the token estimate is one per three bytes, and `doc_prefix` is subtracted from the window budget, so large tables no longer exceed the provider limit. `max_tokens` is not in the space key, so nothing is re-embedded by this change alone.

### Fixed

- Search ranks a wider candidate pool (max(50, 4 x limit) per list), drops repeated chunks (same chunk hash), keeps at most 10 hits per document (`max_per_document` in the API request) and clamps `limit` to 100 in the engine.
- Bulk embedding pages missing chunk hashes with a keyset cursor, marks ready only the documents of the batch it stored, and skips a batch that fails permanently instead of abandoning the others.
- Lexical search runs all words first and, when that finds fewer than K chunks, appends chunks matching any word, so question-style queries get lexical hits. The heading path and the document path are indexed next to the text and weigh more. Postgres stores `chunks.tsv` in each collection's `fts_language` (one GIN index, no query-time vector) and ranks with `ts_rank_cd` normalisation 1. Migrations rebuild the SQLite FTS table and rewrite Postgres `tsv` in batches.

## v0.2.0 - 2026-12-06

Full backup and restore of a local database, and a round of fixes to search, `get`, `push`, `pull` and the docs.

### Added

- `any-rag admin export --out <file.tar.gz>` and `any-rag admin import <file.tar.gz> [--replace]`: full backup and restore of a local database (every tenant, ids, history, tombstones, jobs, cursors), for a local principal in `access.admins` only; local CLI only (refused with `remote.url`). Import refuses a non-empty database unless `--replace`, and a non-admin run is refused before the database is opened or created. See the admin backup guide, which includes a Kubernetes procedure (one-off pod).
- The archive is a `.tar.gz` (`manifest.json` with format, dialect, schema version, instance id, creation time and row counts, then one NDJSON file of raw rows per table), portable between SQLite and Postgres. Restore runs in one transaction, restores feed and space counters and rebuilds the FTS, vec0 and HNSW indexes.
- Hardening of export and import: import refuses an archive whose table list differs from the store's backup tables before anything is wiped, and a line holding more than one JSON value or trailing text; the first Ctrl-C stops either command (a second one kills the process) and removes temp and spool files; I/O errors and cancellation are no longer reported as an invalid archive.

### Fixed

- Search hits carry a snippet (an excerpt around the best query match) in the CLI, API, MCP and remote client.
- `search` with a blank or whitespace-only query is a usage error (exit 2) in the CLI, a 400 in the API and a tool error in MCP.
- `get` prints `status: deleted` and `deleted_at` for a deleted document, and the web document page marks it deleted.
- `push` and `pull` of a collection that does not exist fail without a "pushed" or "pulled" success line; the report prints on error only when it holds applied or conflicting work.

### Documentation

- `ingest` does not remove documents whose files are gone; use `delete`.

## v0.1.0 - 2026-12-06

First release: one `CGO_ENABLED=0` binary, `any-rag`, for retrieval over Markdown, as a local CLI, an MCP server (stdio and streamable HTTP), an HTTP service with a web UI, and a remote client of that service. Zips for linux, darwin and windows on amd64 and arm64, a multi-arch image and a helm chart.

### Modes

- Local CLI: `collections list|create|delete`, `ingest <path|dir|glob|->` (`--wait`, `--path` for stdin), `search` (`--k`, `--methods`), `get <collection>/<path>` or `--chunk`, `delete`, `jobs list|get`, `export`, `import`, `push`, `pull`, `login`, `logout`, `whoami`, `serve`, `mcp`, `ui`, `models list|pull`, `config validate|show|schema` and `version`, with `-o text|json` on the data commands. Locally `ingest` returns once the embeddings are stored.
- `any-rag serve` runs the roles of `server.roles` in one process: `api` (`/api/v1`, described by `docs/reference/openapi.yaml`, a contract test checks every route), `mcp` (stateless streamable HTTP at `/mcp`), `ui` and `worker` (queue workers), plus `/healthz`, `/readyz` and graceful shutdown. Uploads return 202 with job ids once the document is stored; embedding is asynchronous and the job status is queryable.
- `any-rag mcp` serves the tools `search`, `get_document`, `get_chunk`, `list_collections`, `ingest`, `delete_document` and `job_status` over stdio on the official MCP Go SDK: stdout carries only protocol frames, logs go to stderr, and every request read before stdin closes is answered. Tool inputs are bounded and tool errors are fixed messages.
- Web UI (`any-rag ui`, or the `ui` role of `serve`): collections, Markdown upload, search with highlighted snippets, document view, jobs with htmx polling; server-rendered, vendored htmx 2.0.8, strict CSP, CSRF token on forms.
- Remote client: with `remote.url` set (YAML or `ANY_RAG_REMOTE__URL`) every data command, `any-rag mcp` and `any-rag ui` run through the remote API; the remote decides subject, groups and tenant from the token (`remote.token`, `ANY_RAG_REMOTE__TOKEN`, or the cached login). A token is never sent over cleartext http to a non-loopback host, nor followed across a redirect to one.

### Storage, ingestion and search

- SQLite (WAL, one writer, read-only pool for reads, sqlite-vec `vec0` per embedding space or an exact scan) and PostgreSQL with pgvector (halfvec, a partial HNSW index per space, iterative scans); forward-only migrations applied at start under a lock; one stable instance id per database.
- Every row carries a tenant id; store methods take the tenant from the principal only, and a conformance suite (`storetest`) runs the same cases on both stores.
- Markdown chunking on goldmark with GFM tables and front matter: a paragraph, list item, code block, table or quote is the smallest retrievable unit, with heading path, line range and offsets. A streaming splitter keeps memory bounded (a 100 MB file is tested), and paragraphs longer than the model limit are embedded as overlapping windows and stay fully searchable.
- Jobs queue in the database (status-guarded table, dedup, leases, reaper, backoff, dead letter, LISTEN/NOTIFY wake-ups on Postgres); unchanged content is a no-op; documents survive restarts and pending ones are embedded after one.
- Hybrid search: vector KNN and lexical (SQLite FTS5 bm25, Postgres `ts_rank_cd` with a per-collection `fts_language`) fused by reciprocal rank fusion, with the read-group and tenant filters inside the SQL.
- Embedders: OpenAI-compatible `/v1/embeddings` (batching, bounded concurrency, retries honouring `Retry-After`, `extra_body`, prefixes, normalisation) and the in-process all-MiniLM-L6-v2 (pure Go, 384 dims), its files pinned by revision and SHA-256 (`any-rag models pull`). Every collection is bound to an embedding space key; changing a collection's model re-embeds it and never mixes vectors.

### Auth, access and tenancy

- OIDC resource server: bearer tokens verified against the issuer's discovery and JWKS (issuer, audience, expiry with 30s skew, asymmetric algorithms only, key refetches floored at one per 30s, 10s issuer timeout); every 401 names `/.well-known/oauth-protected-resource`; claims map to groups (`auth.claims.groups`, prefix, map) and tenant.
- Web login with the authorization code flow and PKCE (public client); the session is an AES-GCM sealed HttpOnly cookie keyed from `ui.session_key`.
- CLI login: `any-rag login` (device flow, or `--browser` with PKCE on a loopback redirect), tokens cached per remote in a 0600 file and refreshed; `logout`, `whoami`.
- Access rules in YAML (first match wins, globs on collection and path, admin groups) stamp read and write groups on each document; search, get, chunks, sync and the UI never return what the caller cannot read, and writes need a write group. A rules change restamps the documents.
- `serve` and `ui` refuse a non-loopback listen address without OIDC unless `--insecure` is given.

### Sync

- `any-rag push` and `any-rag pull` sync a local collection with a remote through `/api/v1/sync/changes` and `/sync/apply`, incrementally (cursors per remote and tenant in the database), with deletes as tombstones, optimistic conflicts on push (`--force`, `--skip`, `--dry-run`) and last writer wins on pull; `pull --full` mirrors the remote. Tombstones are collected after `sync.tombstone_retention`; an older cursor gets 410.
- Offline bundles: `any-rag export --out F` and `any-rag import F` (`.tar.gz` of NDJSON records with embeddings, bounded when read).

### Configuration

- Layered config (defaults, YAML, `ANY_RAG_` ENV with `__`, flags), `${VAR}` and `${VAR:-default}` expansion, strict decoding with full unknown-key paths, every config error exits 78 naming the key; `config show` redacts secrets.
- Generated references in `docs/reference/` (config schema, config table with ENV names and defaults, CLI reference); CI fails when they are stale.

### Operations

- `GET /metrics` (Prometheus) in `serve`: HTTP requests and duration by route, jobs by kind and state, job, embedder and search durations, build info; on the main listener or `server.metrics.listen`, off with `server.metrics.enabled: false`.

### Release and deploy

- Release on a `vX.Y.Z` tag that is an ancestor of `main`, with this CHANGELOG section as the notes: zips `any-rag_<version>_<os>_<arch>.zip` (binary, `LICENSE`, `README.md`, `THIRD_PARTY_NOTICES/`), `checksums.txt` (SHA256), an SBOM per zip, the non-root distroless image with MiniLM baked in on `ghcr.io/szymonrychu/any-rag` (and Docker Hub when its credentials are configured), and the chart on `oci://ghcr.io/szymonrychu/charts`.
- `docker-compose.yml` (SQLite on a volume, profile `postgres` adds pgvector) and the helm chart `charts/any-rag` (Deployment, Service, ConfigMap, optional Ingress and PVC, probes, Secret references by name only, optional ServiceMonitor).

### Documentation

- README, quickstarts per mode (local CLI, service and container, MCP stdio, MCP HTTP, remote client), a run page per mode under `docs/running/` (also Kubernetes and the web UI), an install page, concepts, guides (OIDC and access, sync, embedders, operations) and validated configs under `examples/`. CI runs every quickstart and run page that needs no external service verbatim, the service quickstart against the release image, and the acceptance checklist is `docs/release/v0.1.0-acceptance.md`.

### Security

- Jobs are scoped: a non-admin sees the jobs it submitted and the jobs of collections it can read; system jobs only admins see.
- Tokens, refresh tokens and claim values are never printed or logged; a 401 is logged at Debug with a fixed reason; error bodies carry no store detail.
- gitleaks runs in pre-commit and CI; dependencies are checked against a permissive license allowlist; GitHub Actions are pinned by SHA.
