## any-rag meta

Set, unset and find document meta (and internal meta)

### Options

```
  -h, --help            help for meta
  -o, --output string   output format: text or json (default "text")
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
* [any-rag meta fields](any-rag_meta_fields.md)	 - List the internal_meta field definitions of the config or the remote instance
* [any-rag meta find](any-rag_meta_find.md)	 - List the readable documents holding a meta key, optionally with an exact value
* [any-rag meta set](any-rag_meta_set.md)	 - Set meta keys of a document (needs a write group)
* [any-rag meta unset](any-rag_meta_unset.md)	 - Remove meta keys of a document (needs a write group)

