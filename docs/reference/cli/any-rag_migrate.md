## any-rag migrate

Migrate the local database to the latest schema and exit

### Synopsis

Open the configured local database (the SQLite file of the local tenant, or
Postgres), apply every pending migration and exit. Meant for init containers and
CI; startup migration is unchanged. Refused when remote.url is set.

```
any-rag migrate [flags]
```

### Options

```
  -h, --help            help for migrate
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

