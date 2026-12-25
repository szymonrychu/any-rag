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

Parts: a document has parts 1 to N, at most about 2000 bytes each. A `search` hit holds the part that matched, with `part` and `parts`; hits that do not fit one answer are left out and counted in `note`. `get_document` with `content: true` (or `part`) returns as many parts as fit one answer (about 18,000 tokens and 44,000 characters). To read on, pass `next_cursor` as `cursor`. `part` jumps to any part; such an answer is for reading only. A long chunk from `get_chunk` stops the same way.

Replacing: read the document from part 1 to its last part, following `next_cursor`; the last answer carries `base_hash`. A change of the document in between voids the cursor. `ingest` refuses to overwrite a document that does not fit one answer unless `base_hash` comes from such a read of its current version (the `content_hash` is not accepted); the same content again (also with other line ends or trailing spaces) is always allowed. The CLI and the HTTP API are not limited: `any-rag get <collection>/<path> --content` prints everything, the document route takes `?content=true` (and `?parts=true`), and the search body takes `include_content`.

Small answers: `search` with `brief: true` returns only id, collection, path, score, heading_path and a short snippet per hit (no context, links or document content), and `find_by_meta` with `brief: true` only collection, path, title and status. The HTTP API takes `brief` in the search body and `?brief=true` on the meta route; the CLI has `--brief` on `search` and `meta find`.

When the embedding provider is unavailable (transport error, over 15 seconds, 429 or 5xx), `search` answers with lexical results and says so, with the cause: `note` over MCP, the `X-Any-Rag-Note` header over HTTP, a `note:` line on stderr in the CLI. A search whose chosen `methods` lack `lexical` fails instead, as does a rejected request (401, 403, 404) or a wrong dimension.
