## any-rag models

Manage the local embedding model cache

### Options

```
  -h, --help   help for models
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
* [any-rag models list](any-rag_models_list.md)	 - List known local models and whether they are cached
* [any-rag models pull](any-rag_models_pull.md)	 - Download models into the cache, verified against their pinned SHA-256 (all known models when none is named)

