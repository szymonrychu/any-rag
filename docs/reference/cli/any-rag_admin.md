## any-rag admin

Administer the local database (full backup export and import)

### Synopsis

Commands for the operator of a local database. They open the database directly,
never a remote, and need a local principal in access.admins.

### Options

```
  -h, --help   help for admin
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
* [any-rag admin export](any-rag_admin_export.md)	 - Write a full backup of the local database (every tenant, every table) to a .tar.gz
* [any-rag admin import](any-rag_admin_import.md)	 - Restore a full backup into the local database

