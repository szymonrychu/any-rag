## any-rag search

Search chunks and print ranked hits with citations

```
any-rag search <query> [flags]
```

### Options

```
      --collection strings   collection to search (repeatable; default all readable)
  -h, --help                 help for search
      --k int                maximum hits (default 10)
      --mode string          hybrid, vector or lexical (default "hybrid")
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

