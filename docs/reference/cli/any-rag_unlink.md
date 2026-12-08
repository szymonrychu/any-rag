## any-rag unlink

Remove the links from the first document to the second (all relations unless --relation)

```
any-rag unlink <collection>/<path> <collection>/<path> [flags]
```

### Options

```
  -h, --help              help for unlink
  -o, --output string     output format: text or json (default "text")
      --relation string   relation: relates_to, builds_on, derived_from, contradicts, supersedes or see_also (default relates_to)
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

