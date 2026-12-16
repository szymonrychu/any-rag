# Web UI

Pages for collections, Markdown upload, search with highlighted snippets and a via line per hit, a graph map of the most linked documents and a query subgraph (`/graph`), documents (numbered Markdown source with the matched chunk marked) and jobs. Two ways to run it:

- `any-rag ui` on your machine: serves the UI over the local database (or the remote, when `remote.url` is set) as one fixed principal, so it refuses a non-loopback listen without `--insecure`. Config: [`examples/web-ui/.any-rag/config.yaml`](../../examples/web-ui/.any-rag/config.yaml) (`127.0.0.1:7880`).
- `any-rag serve` with the `ui` role (the default roles include it): the shared UI of a [compose](service-compose.md) or [chart](kubernetes.md) deployment. With `auth.oidc.issuer` set it signs users in through the identity provider and needs `ui.session_key` (from `ANY_RAG_UI__SESSION_KEY`) and `auth.oidc.client_id` ([OIDC guide](../guides/oidc-and-access.md)).

- The session is an encrypted cookie keyed by `ui.session_key`: no server state, no refresh token and no sliding renewal. It lasts `ui.session_ttl` from sign-in (default `8h`, at least `5m`, at most `24h`), whatever the ID token's own expiry is (an identity provider often issues 60 seconds); the ID token is fully verified, expiry included, at sign-in. Then the user is sent to sign in again, and the tenant choice ends with the session. Changing the key signs everybody out. **A group removed at the identity provider keeps working in the web UI until the session ends**, so choose a TTL you can live with; API and MCP bearer tokens are checked on every request and are not affected.
- A POST whose session has ended (a form left open) is not lost: the answer is a 401 page that says the sign-in ended and nothing was saved, with a link that signs in in a new tab and a "Send again" button that posts the same fields to the same path, only as the same login and in the same tenant. The fields are shown only when the request passed the CSRF check; a file upload (the collection upload form) is not kept and must be chosen again. The page is sent `Cache-Control: private, no-store`. The browser keeps the session cookies for 24 hours past the end only so the page can name the login and tenant; an ended session never authenticates anything. The hidden sealed field ties the resend to that login, tenant and path: sent as another login or tenant, with no tenant chosen, or with a broken or old field, nothing is saved and the page comes back with the text kept. If the old cookies cannot be read, there is no Send again button and the text is shown read-only to copy. **The field is valid for 24 hours and is not single-use**: a second "Send again", Back and resubmit, or a saved copy of the page repeats the POST and can create the same document or upload twice, so check the result before sending again.
A user granted several tenants (`tenancy.tenants`) picks one at the top of the sidebar, like a Keycloak realm: the choice scopes every page and applies as soon as it is selected.
A user granted several tenants (`tenancy.tenants`) who has chosen none (and has no `tenancy.default_tenant` among them) gets a page with a button per tenant on GET instead of a 403; POST, API and MCP requests stay 403 until one is chosen.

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
