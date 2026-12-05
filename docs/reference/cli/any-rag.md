## any-rag

RAG service, CLI and MCP server in a single binary

### Options

```
      --config string         path to the config file (default: $ANY_RAG_CONFIG, ./any-rag.yaml, user config dir)
      --database-url string   database URL
  -h, --help                  help for any-rag
      --log-format string     log format: text or json
      --log-level string      log level: debug, info, warn, error
  -o, --output string         output format: text or json (default "text")
```

### SEE ALSO

* [any-rag collections](any-rag_collections.md)	 - List, create and delete collections
* [any-rag config](any-rag_config.md)	 - Inspect the effective configuration
* [any-rag delete](any-rag_delete.md)	 - Delete a document
* [any-rag get](any-rag_get.md)	 - Show a document's metadata or one chunk
* [any-rag ingest](any-rag_ingest.md)	 - Ingest markdown files, directories or globs; "-" reads one document from stdin
* [any-rag jobs](any-rag_jobs.md)	 - Inspect queue jobs
* [any-rag models](any-rag_models.md)	 - Manage the local embedding model cache
* [any-rag search](any-rag_search.md)	 - Search chunks and print ranked hits with citations
* [any-rag serve](any-rag_serve.md)	 - Run the HTTP service (API and queue worker, per server.roles)
* [any-rag version](any-rag_version.md)	 - Print build information
* [any-rag whoami](any-rag_whoami.md)	 - Print the principal commands run as (subject, tenant, groups, admin)

