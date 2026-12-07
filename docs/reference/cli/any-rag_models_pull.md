## any-rag models pull

Download models into the cache, verified against their pinned SHA-256 (all known models when none is named)

```
any-rag models pull [model...] [flags]
```

### Options

```
  -h, --help   help for pull
```

### Options inherited from parent commands

```
      --config string         path to the config file (default: $ANY_RAG_CONFIG, ./any-rag.yaml, user config dir)
      --database-url string   database URL
      --log-format string     log format: text or json
      --log-level string      log level: debug, info, warn, error
      --tenant string         local tenant: the tenant of the local principal and, with sqlite, its own database file (ANY_RAG_TENANT wins over this flag)
```

### SEE ALSO

* [any-rag models](any-rag_models.md)	 - Manage the local embedding model cache

