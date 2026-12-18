# Quickstart: remote client

With `remote.url` set, the data commands (ingest, search, get, delete, collections, jobs, export, import, whoami), `any-rag mcp` and `any-rag ui` talk to that instance instead of a local database; without it they use the local database. `push` and `pull` always work on the local database and exchange changes with the remote (`--remote`, default `remote.url`). `serve` ignores `remote.url` and always uses its own database. The remote decides tenant and groups from your token; nothing in the client config can widen access.

Start from [`examples/remote-client/.any-rag/config.yaml`](../../examples/remote-client/.any-rag/config.yaml) (replace the example.com hosts):

```sh
cd examples/remote-client
any-rag config validate
any-rag login              # device flow; --browser for a loopback redirect
any-rag whoami
any-rag search "release notes" --collection notes
```

In CI skip `login` and export `ANY_RAG_REMOTE__TOKEN`. Plain `http://` is accepted only for loopback hosts, because it would send the token in clear.

The same commands against a server on loopback (the [MCP over HTTP](mcp-http.md) example, no auth), with `remote.url` overridden from the environment:

```sh ci
(cd examples/mcp-http && any-rag models pull && any-rag ingest ../local-cli/notes --collection notes)
(cd examples/mcp-http && exec any-rag serve 2>/dev/null) &
server=$!
curl -sf --retry 30 --retry-delay 1 --retry-connrefused http://127.0.0.1:7878/readyz
cd examples/remote-client
export ANY_RAG_REMOTE__URL=http://127.0.0.1:7878
any-rag config validate
any-rag whoami
any-rag search "how are hits cited" --collection notes
kill "$server"
```

Sync a local collection with the remote (the remote wins on pull):

```sh
any-rag push --collection notes --dry-run
any-rag push --collection notes
any-rag pull --collection notes
```

`any-rag logout` revokes the cached login at the identity provider and forgets it; the login is refreshed on use, before each request. CI runs push and pull against a loopback server in the [sync guide](../guides/sync.md).
