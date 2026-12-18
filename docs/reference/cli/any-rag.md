## any-rag

RAG service, CLI and MCP server in a single binary

### Options

```
      --config string         path to a config file layered over the discovered ones (default: $ANY_RAG_CONFIG); discovery: user config dir, then .any-rag/ from $HOME down to the working directory, then $ANY_RAG_DIR
      --database-url string   database URL
  -h, --help                  help for any-rag
      --log-format string     log format: text or json
      --log-level string      log level: debug, info, warn, error
      --tenant string         local tenant: the tenant of the local principal and, with sqlite, its own database file (ANY_RAG_TENANT wins over this flag)
```

### SEE ALSO

* [any-rag admin](any-rag_admin.md)	 - Administer the local database (full backup export and import)
* [any-rag collections](any-rag_collections.md)	 - List, create and delete collections
* [any-rag config](any-rag_config.md)	 - Inspect the effective configuration
* [any-rag delete](any-rag_delete.md)	 - Delete a document
* [any-rag eval](any-rag_eval.md)	 - Score search against labelled queries: Recall@5/10/20, MRR@10, latency
* [any-rag export](any-rag_export.md)	 - Write collections (documents, tombstones, embeddings) to a .tar.gz bundle
* [any-rag get](any-rag_get.md)	 - Show a document's metadata or one chunk
* [any-rag graph](any-rag_graph.md)	 - Show the most linked documents and the links among them
* [any-rag import](any-rag_import.md)	 - Apply a bundle through the ingest path; "-" reads it from stdin
* [any-rag ingest](any-rag_ingest.md)	 - Ingest markdown files, directories or globs; "-" reads one document from stdin
* [any-rag jobs](any-rag_jobs.md)	 - Inspect queue jobs
* [any-rag link](any-rag_link.md)	 - Link the first document to the second, which must exist
* [any-rag links](any-rag_links.md)	 - List the readable links of a document, both directions
* [any-rag login](any-rag_login.md)	 - Sign in to the remote instance and cache the token
* [any-rag logout](any-rag_logout.md)	 - Revoke and forget the cached token of the remote instance
* [any-rag mcp](any-rag_mcp.md)	 - Run the MCP server over stdio (proxies to the remote when remote.url is set)
* [any-rag meta](any-rag_meta.md)	 - Set, unset and find document meta (and internal meta)
* [any-rag migrate](any-rag_migrate.md)	 - Migrate the local database to the latest schema and exit
* [any-rag models](any-rag_models.md)	 - Manage the local embedding model cache
* [any-rag pull](any-rag_pull.md)	 - Apply a remote's changes of a collection to the local database (the remote wins)
* [any-rag push](any-rag_push.md)	 - Send the local changes of a collection to a remote
* [any-rag search](any-rag_search.md)	 - Search chunks and print ranked hits with citations
* [any-rag serve](any-rag_serve.md)	 - Run the HTTP service (API and queue worker, per server.roles)
* [any-rag skills](any-rag_skills.md)	 - Show and install the agent skills
* [any-rag ui](any-rag_ui.md)	 - Run the web UI on the local machine (browses the remote when remote.url is set)
* [any-rag unlink](any-rag_unlink.md)	 - Remove the links from the first document to the second (all relations unless --relation)
* [any-rag version](any-rag_version.md)	 - Print build information
* [any-rag whoami](any-rag_whoami.md)	 - Print the principal commands run as (subject, tenant, groups, admin)

