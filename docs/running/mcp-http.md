# MCP over HTTP

`any-rag serve` mounts a stateless streamable-HTTP MCP endpoint at `/mcp` when `server.roles` has `mcp`, next to the API and the worker. Config: [`examples/mcp-http/.any-rag/config.yaml`](../../examples/mcp-http/.any-rag/config.yaml) (loopback `127.0.0.1:7878`, no auth).

```sh ci
cd examples/mcp-http
any-rag models pull
any-rag ingest ../local-cli/notes --collection notes
any-rag serve 2>/dev/null &
server=$!
curl -sf --retry 30 --retry-delay 1 --retry-connrefused http://127.0.0.1:7878/readyz
curl -sf -X POST http://127.0.0.1:7878/mcp \
  -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' | grep -q '"search"'
kill "$server"
```

In your own shell run `any-rag serve` in one terminal and point the MCP client at `http://127.0.0.1:7878/mcp`. Without `auth.oidc.issuer` every client is the local principal, so the server binds loopback only (`--listen` elsewhere needs OIDC, or `--insecure` on a trusted network). With an issuer, clients send a bearer token; a missing one gets `401` with a `WWW-Authenticate` header pointing at the protected-resource metadata. See the [quickstart](../quickstart/mcp-http.md).
