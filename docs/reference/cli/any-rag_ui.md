## any-rag ui

Run the web UI on the local machine (browses the remote when remote.url is set)

### Synopsis

Serve the web UI over the same service the data commands use: the local database, or the remote instance when remote.url is set.

A listen address that is not loopback is refused unless --insecure is given: the UI acts as one fixed principal.

```
any-rag ui [flags]
```

### Options

```
  -h, --help            help for ui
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

