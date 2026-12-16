# Guide: OIDC and access

any-rag is a resource server, never an authorization server: it verifies bearer tokens from your identity provider (IdP) and maps their claims to a principal of subject, tenant and groups. The access rules decide what that principal may read and write. Full config keys: [config reference](../reference/config.md). Example config: [`examples/oidc`](../../examples/oidc/.any-rag/config.yaml).

## 1. Register clients at the IdP

Any OIDC provider that publishes discovery at `<issuer>/.well-known/openid-configuration` works. Create:

- A public client for the CLI (`auth.oidc.client_id`): device authorization grant enabled (and the authorization code grant with PKCE for `any-rag login --browser`, redirect `http://127.0.0.1/callback` with any port), scopes `openid offline_access`.
- A public client for the web UI (the `ui` role): authorization code with PKCE, redirect `<server.public_url>/auth/callback`. It may be the same client as the CLI one.
- An audience: access tokens must carry `auth.oidc.audience` in `aud` (an audience mapper or resource indicator, depending on the provider). any-rag rejects tokens for other audiences, it never passes them on.
- A claim with the user's groups in access tokens and ID tokens, and optionally one with the tenant.

## 2. Configure the server

Set `auth.oidc.issuer` (https; http only on loopback), `auth.oidc.audience`, `server.public_url` (the RFC 9728 resource, advertised at `/.well-known/oauth-protected-resource`; `/mcp` has its own document at `/.well-known/oauth-protected-resource/mcp` with resource `<server.public_url>/mcp`; both list `scopes_supported` as `openid profile email offline_access`, which a 401 also names in `WWW-Authenticate` as `scope`, so MCP clients request only scopes the OIDC client has), and with the `ui` role also `auth.oidc.client_id` and `ui.session_key` (at least 32 random characters, from `ANY_RAG_UI__SESSION_KEY`). `serve` fetches the issuer's discovery document at startup. Without an issuer every client is the local principal and `serve` refuses a non-loopback listen address.

## 3. Map claims

| Key | Meaning |
|---|---|
| `auth.claims.groups` | claim holding the groups: a top-level name, else a dotted path (`realm_access.roles`, `groups`, `cognito:groups`) |
| `auth.claims.groups_prefix` | stripped from names that carry it, first |
| `auth.claims.groups_map` | then renames groups to the names used in rules |
| `auth.claims.tenant` | claim holding the tenant; empty means `tenancy.default_tenant` |
| `tenancy.require_claim` | `true` rejects a token without the tenant claim with 403 |

A tenant must match `[a-z0-9_-]{1,64}`; a malformed value is a 403, never the default tenant. Tenants are isolated completely: every query is scoped to the token's tenant.

## 4. Access rules

`access.rules` is an ordered list; the first rule matching the collection and path globs wins. A caller needs one of its `write` groups to ingest and one of its `read` groups to see a document in search, get or sync. `access.admins` may create and delete collections. Rules are stamped on documents at ingest, and changing the config re-stamps them in the background (old stamps apply until it finishes). A document no rule matches is hidden from everyone but admins.

## 5. Check it

`config validate` checks the shape; the server rejecting bad tokens needs only a loopback stub of the discovery document, which this block runs verbatim in CI (a real IdP cannot be used there, so token acceptance and claim mapping are covered by unit tests, not here):

```sh ci
cd examples/oidc
any-rag config validate
mkdir -p stub/.well-known
cat >stub/.well-known/openid-configuration <<'JSON'
{"issuer":"http://127.0.0.1:7980","jwks_uri":"http://127.0.0.1:7980/jwks.json","authorization_endpoint":"http://127.0.0.1:7980/auth","token_endpoint":"http://127.0.0.1:7980/token","id_token_signing_alg_values_supported":["RS256"]}
JSON
echo '{"keys":[]}' >stub/jwks.json
trap 'kill $(jobs -p)' EXIT
python3 -m http.server 7980 --bind 127.0.0.1 --directory stub >/dev/null 2>&1 &
retry='--retry-connrefused --retry 30 --retry-delay 1 --retry-all-errors'
curl -sf $retry http://127.0.0.1:7980/jwks.json >/dev/null
export ANY_RAG_DATABASE__DRIVER=sqlite ANY_RAG_DATABASE__URL=file:./oidc.db
export ANY_RAG_AUTH__OIDC__ISSUER=http://127.0.0.1:7980 ANY_RAG_SERVER__PUBLIC_URL=http://127.0.0.1:7981
ANY_RAG_UI__SESSION_KEY=$(head -c 32 /dev/urandom | base64)
export ANY_RAG_UI__SESSION_KEY EMBEDDINGS_API_KEY=unused
any-rag serve --listen 127.0.0.1:7981 >serve.log 2>&1 &
curl -sf $retry http://127.0.0.1:7981/readyz >/dev/null
test "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:7981/api/v1/collections)" = 401
test "$(curl -s -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer not.a.jwt' http://127.0.0.1:7981/api/v1/collections)" = 401
curl -sf http://127.0.0.1:7981/.well-known/oauth-protected-resource | grep -q 127.0.0.1:7980
```

How long a web login lasts is decided by the identity provider (its SSO session and idle times); any-rag has no session lifetime setting, keeps the refresh token in its database and renews on use, see [the web UI](../running/web-ui.md).

The session key above is generated for the test; use a random secret from your secret store. For the client side see the [remote client quickstart](../quickstart/remote-client.md).
