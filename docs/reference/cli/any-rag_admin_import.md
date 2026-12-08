## any-rag admin import

Restore a full backup into the local database

### Synopsis

Restore an archive written by admin export. The database must be empty unless
--replace is given, which wipes every tenant's data first. The archive must
carry the schema version of this binary: restore an older archive with the
binary that wrote it, then export again. Admin only. Stop the server first.

```
any-rag admin import <backup.tar.gz> [--replace] [flags]
```

### Options

```
  -h, --help            help for import
  -o, --output string   output format: text or json (default "text")
      --replace         wipe the database (every tenant) before restoring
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

