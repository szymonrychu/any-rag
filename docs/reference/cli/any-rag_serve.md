## any-rag serve

Run the HTTP service (API and queue worker, per server.roles)

### Synopsis

Serve the HTTP API and run queue workers, as selected by server.roles.

A listen address that is not loopback is refused unless --insecure is given: until OIDC verification lands every client acts as the local principal.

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
      --config string         path to the config file (default: $ANY_RAG_CONFIG, ./any-rag.yaml, user config dir)
      --database-url string   database URL
      --log-format string     log format: text or json
      --log-level string      log level: debug, info, warn, error
  -o, --output string         output format: text or json (default "text")
```

### SEE ALSO

* [any-rag](any-rag.md)	 - RAG service, CLI and MCP server in a single binary

