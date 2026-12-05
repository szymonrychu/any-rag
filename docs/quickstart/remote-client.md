# Quickstart: remote client

With `remote.url` set, the data commands (ingest, search, get, delete, collections, jobs, export, import, whoami), `any-rag mcp` and `any-rag ui` talk to that instance instead of a local database; without it they use the local database. `push` and `pull` always work on the local database and exchange changes with the remote (`--remote`, default `remote.url`). `serve` ignores `remote.url` and always uses its own database. The remote decides tenant and groups from your token; nothing in the client config can widen access.

Start from [`examples/remote-client/any-rag.yaml`](../../examples/remote-client/any-rag.yaml) (replace the example.com hosts):

```sh
cd examples/remote-client
any-rag config validate
any-rag login              # device flow; --browser for a loopback redirect
any-rag whoami
any-rag search "release notes" --collection notes
```

In CI skip `login` and export `ANY_RAG_REMOTE__TOKEN`. Plain `http://` is accepted only for loopback hosts, because it would send the token in clear.

Sync a local collection with the remote (the remote wins on pull):

```sh
any-rag push --collection notes --dry-run
any-rag push --collection notes
any-rag pull --collection notes
```

`any-rag logout` forgets the cached login.
