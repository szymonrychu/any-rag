## any-rag collections create

Create a collection bound to a configured embedder

```
any-rag collections create <name> [flags]
```

### Options

```
      --embedder string       name of a configured embedder (required)
      --fts-language string   full-text search language (default simple)
  -h, --help                  help for create
```

### Options inherited from parent commands

```
      --config string         path to a config file layered over the discovered ones (default: $ANY_RAG_CONFIG); discovery: user config dir, then .any-rag/ from $HOME down to the working directory, then $ANY_RAG_DIR
      --database-url string   database URL
      --log-format string     log format: text or json
      --log-level string      log level: debug, info, warn, error
  -o, --output string         output format: text or json (default "text")
      --tenant string         local tenant: the tenant of the local principal and, with sqlite, its own database file (ANY_RAG_TENANT wins over this flag)
```

### SEE ALSO

* [any-rag collections](any-rag_collections.md)	 - List, create and delete collections

