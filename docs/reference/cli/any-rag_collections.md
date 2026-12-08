## any-rag collections

List, create and delete collections

### Options

```
  -h, --help            help for collections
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
* [any-rag collections create](any-rag_collections_create.md)	 - Create a collection bound to a configured embedder
* [any-rag collections delete](any-rag_collections_delete.md)	 - Delete a collection and its documents
* [any-rag collections list](any-rag_collections_list.md)	 - List collections

