# MCP over stdio

An MCP client starts `any-rag mcp` as a child process and talks over stdin and stdout (logs go to stderr). It uses the local database of its config, or proxies to `remote.url` when set. With a remote, `mcp` starts even without a valid login: each tool call then answers `login required: run 'any-rag login'`, and once you have logged in again the next call works without restarting the MCP client; the server instructions are sent once when a client connects, so they stay empty until the next start even after a new login, and a static `remote.token` the remote refuses no longer stops the start (calls just fail); the token is refreshed on use for as long as the session lives (see [remote client](remote-client.md)). Config: [`examples/mcp-stdio/.any-rag/config.yaml`](../../examples/mcp-stdio/.any-rag/config.yaml); client registration: [`examples/mcp-stdio/mcp.json`](../../examples/mcp-stdio/mcp.json) (set the absolute config path).

```sh ci
cd examples/mcp-stdio
any-rag models pull
any-rag config validate
any-rag ingest ../local-cli/notes --collection notes
printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"run-page","version":"0"}}}' \
  '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"query":"how are hits cited","collections":["notes"]}}}' |
  any-rag mcp --config .any-rag/config.yaml 2>/dev/null | grep '"path":"hello.md"'
```

Tools: `search`, `get_document`, `get_chunk`, `list_collections`, `ingest`, `delete_document`, `job_status`. See the [quickstart](../quickstart/mcp-stdio.md).

Whole documents: `get_document` with `content: true` also returns the full markdown in `content`; `search` with `include_content: true` adds the full markdown of each hit document once, on its first hit, in `document_content`. The HTTP API takes the same options (`?content=true` on the document route, `include_content` in the search body) and the CLI has `any-rag get <collection>/<path> --content`.

Small answers: `search` with `brief: true` returns only id, collection, path, score, heading_path and a short snippet per hit (no context, links or document content), and `find_by_meta` with `brief: true` only collection, path, title and status. The HTTP API takes `brief` in the search body and `?brief=true` on the meta route; the CLI has `--brief` on `search` and `meta find`.

When the embedding provider is unavailable (transport error, over 15 seconds, 429 or 5xx), `search` answers with lexical results and says so, with the cause: `note` over MCP, the `X-Any-Rag-Note` header over HTTP, a `note:` line on stderr in the CLI. A search whose chosen `methods` lack `lexical` fails instead, as does a rejected request (401, 403, 404) or a wrong dimension.
