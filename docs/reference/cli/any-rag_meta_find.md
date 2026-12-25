## any-rag meta find

List the readable documents holding a meta key, optionally with an exact value

```
any-rag meta find <key> [value] [flags]
```

### Options

```
      --brief           only collection, path, title and status of each document
      --cursor string   next cursor of the previous page
  -h, --help            help for find
      --internal        look in internal_meta instead of meta
      --limit int       page size (0 for the default)
```

### Options inherited from parent commands

```
      --config string         path to a config file layered over the discovered ones (default: $ANY_RAG_CONFIG); discovery: user config dir, then .any-rag/ from $HOME down to the working directory, then $ANY_RAG_DIR
      --database-url string   database URL
      --log-format string     log format: text or json
      --log-level string      log level: debug, info, warn, error
  -o, --output string         output format: text or json (default "text")
      --tenant string         local tenant: the tenant of the local principal and, with sqlite, its own database file (ANY_RAG_TENANT wins over this flag)
```

### SEE ALSO

* [any-rag meta](any-rag_meta.md)	 - Set, unset and find document meta (and internal meta)

