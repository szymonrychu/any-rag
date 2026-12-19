# API notes

The REST API is described in [openapi.yaml](openapi.yaml). This page covers the view endpoints, which it does not.

## Views

`views.listen` (default `127.0.0.1:8081`, checked like `server.listen`) is a second listener that serves render-ready JSON for the data the web pages show. It uses the same bearer authentication, tenant header (`X-Any-Rag-Tenant`) and error answers as `/api/v1`. It runs whenever the api role does. It is meant to be reached inside the cluster, never through the public ingress. The pages and the views share the same builders.

| Route | Answer |
|---|---|
| `GET /views/graph?collection&limit&q&method&similar` | `nodes` (`id`, `label`, `kind` document or query, `collection`, `path`, `degree`, `slot`), `edges` (`id`, `source`, `target`, `label`, `kind` link, query or similar, `dashed` for ingest links, `score` for similar) and `layout.mode` (`map`, or `search` with `q`). Without `q` it is the most linked documents (`limit` 50 to 200). With `q` it is a query node, an edge to each hit and the links among hits. `slot` is a key of `slots` in `graph-style` (`c0` to `c7` by collection, `query` for the query node). `similar=0` leaves out the semantic edges. |
| `POST /views/search` | Body as `POST /api/v1/search`. `hits` with `collection`, `path`, `chunk_id`, `heading_path`, `score`, `snippet`, `highlights` (`start` and `end` offsets in UTF-16 code units of `snippet`), `via` (`methods`, `relation`, `seed`), and `related` (the first four) and `more` (the rest). |
| `GET /views/document/{collection}/{path...}?chunk` | `lines` (`n`, `text`, `hit`), `range` and `chunk` when the chunk belongs to the document, details (`status`, `version`, `size_bytes`, `updated_at`, `read_groups`, `write_groups`), `front_matter`, `meta`, `out` and `in` related documents, and `similar` documents among it and its related ones. |
| `GET /views/graph-style` | `layout` (`fcose` name and flat options), `slots` (`fill` and `border` m3e role names per slot) and `selectors` (cytoscape style rules, colour values are m3e role names). |
