## any-rag serve

Run the HTTP service (API and queue worker, per server.roles)

### Synopsis

Serve the HTTP API and run queue workers, as selected by server.roles.

With auth.oidc.issuer set every API request needs a bearer token from that issuer. Without it every client acts as the local principal, so a listen address that is not loopback is refused unless --insecure is given.

A local tenant (--tenant or ANY_RAG_TENANT) also applies to serve: it becomes the server's default tenant and selects the per-tenant sqlite file.

```
any-rag serve [flags]
```

### Options

```
  -h, --help            help for serve
      --insecure        allow a non-loopback listen address without authentication
      --listen string   listen address (overrides server.listen)
```

### Options inherited from parent commands

```
      --config string         path to a config file layered over the discovered ones (default: $ANY_RAG_CONFIG); discovery: user config dir, then .any-rag/ from $HOME down to the working directory, then $ANY_RAG_DIR
      --database-url string   database URL
      --log-format string     log format: text or json
      --log-level string      log level: debug, info, warn, error
      --tenant string         local tenant: the tenant of the local principal and, with sqlite, its own database file (ANY_RAG_TENANT wins over this flag)
```

### SEE ALSO

* [any-rag](any-rag.md)	 - RAG service, CLI and MCP server in a single binary

