## any-rag models

Manage the local embedding model cache

### Options

```
  -h, --help   help for models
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
* [any-rag models list](any-rag_models_list.md)	 - List known local models and whether they are cached
* [any-rag models pull](any-rag_models_pull.md)	 - Download models into the cache, verified against their pinned SHA-256 (all known models when none is named)

