# Remote client

With `remote.url` set, the data commands, `any-rag mcp` and `any-rag ui` talk to that instance instead of a local database; the remote decides tenant and groups from your token. Config: [`examples/remote-client/.any-rag/config.yaml`](../../examples/remote-client/.any-rag/config.yaml) (replace the example.com hosts). Plain `http://` is accepted only for loopback hosts.

```sh
cd examples/remote-client
any-rag config validate
any-rag login          # device flow; --browser for a loopback redirect
any-rag whoami
any-rag search "release notes" --collection notes
```

The cached login is used per request, not once per process: when the access token (Keycloak issues one that lasts a minute) has less than 30 seconds left, the client refreshes it from the refresh token, so a long command, `any-rag ui` or `mcp` keeps working for as long as the identity provider keeps the session. Processes share the cache under a lock file next to it (`tokens.json.lock`), so each refresh token is used once even when several run at the same time. A request answered with 401 is repeated once with a newer token when its body can be replayed. The login ends only when the identity provider refuses the refresh (`invalid_grant`, for example after its idle time): then every call says `login required: run 'any-rag login'`, and the next call after a new `login` works without a restart. `any-rag logout` revokes the refresh token at the identity provider (a warning on stderr if that fails) and deletes it from the cache. A cached token is never sent over cleartext http to a host that is not loopback.

In CI or scripts skip `login` and export `ANY_RAG_REMOTE__TOKEN`. The same flow against a server on loopback (the [MCP over HTTP](mcp-http.md) example, no auth), overriding `remote.url` from the environment:

```sh ci
(cd examples/mcp-http && any-rag models pull && any-rag ingest ../local-cli/notes --collection notes)
(cd examples/mcp-http && exec any-rag serve 2>/dev/null) &
server=$!
curl -sf --retry 30 --retry-delay 1 --retry-connrefused http://127.0.0.1:7878/readyz
cd examples/remote-client
export ANY_RAG_REMOTE__URL=http://127.0.0.1:7878
any-rag whoami
any-rag search "how are hits cited" --collection notes
kill "$server"
```

`push` and `pull` sync a local collection with the remote ([sync guide](../guides/sync.md)). More in the [quickstart](../quickstart/remote-client.md).
