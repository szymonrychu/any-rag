# Quickstart: MCP over streamable HTTP

`any-rag serve` mounts a stateless streamable-HTTP MCP endpoint at `/mcp` when `server.roles` has `mcp`, next to the HTTP API (`/api`, [OpenAPI](../reference/openapi.yaml)), behind the same authentication.

```sh
cd examples/mcp-http
any-rag models pull
any-rag ingest ../local-cli/notes --collection notes
any-rag serve
```

In another terminal:

```sh
curl -s http://127.0.0.1:7878/readyz
curl -s -X POST http://127.0.0.1:7878/mcp \
  -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

Point an MCP client at `http://127.0.0.1:7878/mcp`. Without `auth.oidc.issuer` every client is the local principal, so `serve` binds loopback only (a non-loopback `--listen` needs OIDC or `--insecure`). With an issuer, clients send a bearer token and a missing one gets `401` with a `WWW-Authenticate` header pointing at the protected-resource metadata.
