## any-rag import

Apply a bundle through the ingest path; "-" reads it from stdin

### Synopsis

Apply an export bundle. Documents go through the normal ingest path (chunking,
groups stamped from this instance's access rules); embeddings are taken only
when the bundle's embedding space is the collection's, else documents are
embedded here. Each file of the bundle is applied to the collection it names,
or to --collection.

```
any-rag import <bundle.tar.gz|-> [flags]
```

### Options

```
      --collection string   apply every file to this collection (default: the one each file names)
  -h, --help                help for import
  -o, --output string       output format: text or json (default "text")
      --wait                wait until the imported documents are embedded (default true)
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

