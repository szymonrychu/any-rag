# Web UI

Pages for collections, Markdown upload, search with highlighted snippets and a via line per hit, a graph map of the most linked documents and a query subgraph (`/graph`), documents (numbered Markdown source with the matched chunk marked; a search hit marks and scrolls to the part that matched) and jobs. Two ways to run it:

- `any-rag ui` on your machine: serves the UI over the local database (or the remote, when `remote.url` is set) as one fixed principal, so it refuses a non-loopback listen without `--insecure`. Config: [`examples/web-ui/.any-rag/config.yaml`](../../examples/web-ui/.any-rag/config.yaml) (`127.0.0.1:7880`).
- `any-rag serve` with the `ui` role (the default roles include it): the shared UI of a [compose](service-compose.md) or [chart](kubernetes.md) deployment. With `auth.oidc.issuer` set it signs users in through the identity provider and needs `ui.session_key` (from `ANY_RAG_UI__SESSION_KEY`) and `auth.oidc.client_id` ([OIDC guide](../guides/oidc-and-access.md)).

- How long a login lasts is decided by the identity provider (Keycloak), never by any-rag: there is no session lifetime setting. The cookie is only a random handle (HttpOnly, Secure on https, SameSite=Lax; its 400 day age is the browser maximum and means nothing). The session itself lives in the database (table `ui_sessions`, outside backups and exports), sealed under `ui.session_key`: the refresh token, the ID token and the identity. So a restart loses nothing, every replica sees one session, and changing the key signs everybody out.
- A request that finds less than 30 seconds (or a quarter of the token lifetime, if less) left refreshes the tokens, one replica at a time; nothing refreshes in the background, so an unused session ends by the identity provider's own idle time. Every refresh reads the ID token again, so a group removed at the identity provider stops working within one token lifetime. A refresh answer without an ID token, for another `sub`, or whose claims cannot be mapped to a principal ends the session. Scopes are `openid` and `profile`; groups come from `auth.claims.groups` and no longer sit in a cookie, so any number fits.
- When the identity provider ends the session (`invalid_grant`), a GET goes to sign in with `next` set to the page the person was on (for an htmx request, the page named by `HX-Current-URL` on this site); with the identity provider's session still alive that is invisible. When the identity provider cannot be reached, the session is kept and the current identity is used until its expiry plus 30 seconds; after that the answer is 503 with `Retry-After: 5` and a page saying the sign-in is kept. Several tabs may sign in at once.
- Logout (a POST with the CSRF token) revokes the refresh token, deletes the session and sends the browser to the identity provider's end session endpoint with `id_token_hint`, through a small page of this site that navigates there (a form POST redirected to another origin is blocked by `form-action 'self'`).
- A POST whose session has ended (a form left open) answers a 401 page, and one whose renewal is failing answers a 503 page; both say nothing was saved, are sent `Cache-Control: private, no-store` and echo nothing. The only POST form in the UI is the collection upload: the page tells you to choose the file again. The body is never read, and never parsed before the request is authenticated. The 401 page has a link that signs in in a new tab; the 503 page says the sign-in is kept. An ended session never authenticates anything.

A user granted several tenants (`tenancy.tenants`) picks one at the top of the sidebar, like a Keycloak realm: the choice scopes every page and applies as soon as it is selected. It is kept in a cookie sealed to the login's subject, so it survives a new sign-in of the same person and is ignored for another. One who has chosen none (and has no `tenancy.default_tenant` among them) gets a page with a button per tenant on GET instead of a 403; POST, API and MCP requests stay 403 until one is chosen.

The graph is drawn by cytoscape.js with the fcose force layout (layout-base, cose-base and cytoscape-fcose), all vendored under `internal/web/static`, so the strict CSP is unchanged and no external script loads. Nodes are colored by collection, or by top folder when the graph holds one collection, and the legend hides or shows a group. Labels are file names; the best linked documents are labelled first and more labels appear as you zoom in. Pink edges join semantically similar documents: each document's three nearest others among the drawn ones by the cosine of their best pair of windows, at least 0.52, within one embedding space (`POST /api/v1/graph/similar`); the semantic links box hides them. Hover a node for its full path and its edge labels; click it to fade everything outside its neighbourhood and open a details panel with its links, its semantic neighbours with scores, its meta and a preview of its Markdown; double-click opens the document. The toolbar filters by collection, picks the map size (top 50, 100 or 200), finds nodes by name, and can show all labels, hide unlinked documents, fit and re-run the layout.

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
