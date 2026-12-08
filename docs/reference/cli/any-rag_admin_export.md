## any-rag admin export

Write a full backup of the local database (every tenant, every table) to a .tar.gz

### Synopsis

Write a full, end-to-end copy of the local database: ids, history, tombstones,
embeddings, jobs and sync cursors of every tenant. Admin only. Stop the server
first; the archive is spooled in the directory of --out, so that needs room
for the uncompressed data. The file appears only when the export succeeded.

```
any-rag admin export --out <backup.tar.gz> [flags]
```

### Options

```
  -h, --help            help for export
      --out string      archive file to write (required)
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

* [any-rag admin](any-rag_admin.md)	 - Administer the local database (full backup export and import)

