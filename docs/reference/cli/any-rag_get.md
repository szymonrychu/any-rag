## any-rag get

Show a document's metadata or one chunk

```
any-rag get <collection>/<path> | --chunk <id> [flags]
```

### Options

```
      --chunk string   chunk id to show instead of a document
  -h, --help           help for get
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

