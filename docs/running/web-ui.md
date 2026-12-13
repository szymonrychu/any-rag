# Web UI

Pages for collections, Markdown upload, search with highlighted snippets and a via line per hit, a graph map of the most linked documents and a query subgraph (`/graph`), documents (numbered Markdown source with the matched chunk marked) and jobs. Two ways to run it:

- `any-rag ui` on your machine: serves the UI over the local database (or the remote, when `remote.url` is set) as one fixed principal, so it refuses a non-loopback listen without `--insecure`. Config: [`examples/web-ui/.any-rag/config.yaml`](../../examples/web-ui/.any-rag/config.yaml) (`127.0.0.1:7880`).
- `any-rag serve` with the `ui` role (the default roles include it): the shared UI of a [compose](service-compose.md) or [chart](kubernetes.md) deployment. With `auth.oidc.issuer` set it signs users in through the identity provider and needs `ui.session_key` (from `ANY_RAG_UI__SESSION_KEY`) and `auth.oidc.client_id` ([OIDC guide](../guides/oidc-and-access.md)).

The graph is drawn by cytoscape.js, vendored under `internal/web/static`, so the strict CSP is unchanged and no external script loads.

```sh ci
cd examples/web-ui
any-rag models pull
any-rag config validate
any-rag ui 2>/dev/null &
ui=$!
curl -sf --retry 30 --retry-delay 1 --retry-connrefused http://127.0.0.1:7880/collections | grep -q notes
kill "$ui"
```

In your own shell run `any-rag ui` and open `http://127.0.0.1:7880`.
