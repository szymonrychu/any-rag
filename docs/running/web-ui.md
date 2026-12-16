# Web UI

Pages for collections, Markdown upload, search with highlighted snippets and a via line per hit, a graph map of the most linked documents and a query subgraph (`/graph`), documents (the rendered Markdown, or `?view=source` for numbered source lines, with the matched chunk marked) and jobs. Two ways to run it:

- `any-rag ui` on your machine: serves the UI over the local database (or the remote, when `remote.url` is set) as one fixed principal, so it refuses a non-loopback listen without `--insecure`. Config: [`examples/web-ui/.any-rag/config.yaml`](../../examples/web-ui/.any-rag/config.yaml) (`127.0.0.1:7880`).
- `any-rag serve` with the `ui` role (the default roles include it): the shared UI of a [compose](service-compose.md) or [chart](kubernetes.md) deployment. With `auth.oidc.issuer` set it signs users in through the identity provider and needs `ui.session_key` (from `ANY_RAG_UI__SESSION_KEY`) and `auth.oidc.client_id` ([OIDC guide](../guides/oidc-and-access.md)).

A user granted several tenants (`tenancy.tenants`) picks one at the top of the sidebar, like a Keycloak realm: the choice scopes every page and applies as soon as it is selected.

The graph is drawn by cytoscape.js with the fcose force layout (layout-base, cose-base and cytoscape-fcose), all vendored under `internal/web/static`, so the strict CSP is unchanged and no external script loads. Nodes are colored by collection, or by top folder when the graph holds one collection, and the legend hides or shows a group. Labels are file names; the best linked documents are labelled first and more labels appear as you zoom in. Pink edges join semantically similar documents: each document's three nearest others among the drawn ones by the cosine of its mean chunk vector, at least 0.5, within one embedding space (`POST /api/v1/graph/similar`); the semantic links box hides them. Hover a node for its full path and its edge labels; click it to fade everything outside its neighbourhood and open a details panel with its links, its semantic neighbours with scores, its meta and a preview of its Markdown; double-click opens the document. The toolbar filters by collection, picks the map size (top 50, 100 or 200), finds nodes by name, and can show all labels, hide unlinked documents, fit and re-run the layout.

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

## Document page

A document opens in the rendered view: tables, code, quotes, lists, strikethrough, links and task lists. Raw HTML in the Markdown is dropped and links with a dangerous URL (`javascript:`, `vbscript:`, `file:` or `data:`) are emptied, so a document can never run script or inject style. The Source link (`?view=source`) shows the numbered Markdown lines instead and Rendered (`?view=rendered`) switches back; both keep the `chunk` and `q` parameters. Opening a search hit highlights the blocks that overlap the matched chunk and scrolls to the first one (`#hit`) in either view. Front matter is shown in its own panel, not in the rendered text. A `mermaid` fence is an ordinary code block for now. Search snippets and the graph preview stay plain text.

Images load only from the same origin (the CSP says `img-src 'self'`), so an image with an external URL shows its alt text. Links with a `data:`, `javascript:`, `vbscript:` or `file:` destination (entities and escapes resolved first) are emptied, such an autolink is shown as plain text and such an image is replaced by its alt text. The matched passage panel renders a code chunk as a code block, a list item as a list item and marks the query words with `<mark>`; it never treats a passage as a document with front matter. A passage is rebuilt from its document lines (fences, bullets, numbers and quote depth kept) only while the rendering still shows the words of the stored text. When the document has changed since the chunk was stored, or the chunk is an HTML block (the stored text has its tags stripped, and raw HTML is never rendered), the panel shows the stored text instead: as escaped text in a `pre` block for a paragraph chunk (so merged code is not turned into headings or emphasis), and for a list item or quote as a bullet or quote without its original number, or as the same escaped text when that would lose words.
