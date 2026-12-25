## any-rag search

Search chunks and print ranked hits with citations

```
any-rag search <query> [flags]
```

### Options

```
      --brief                only citation, score, heading and a short snippet of each hit
      --collection strings   collection to search (repeatable; default all readable)
      --context int          neighbouring chunks on each side of a hit, 0 to 3 (JSON output only)
  -h, --help                 help for search
      --k int                maximum hits (default 10)
      --methods strings      ranked lists to fuse: vector, lexical, graph (default [vector,lexical,graph])
  -o, --output string        output format: text or json (default "text")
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

