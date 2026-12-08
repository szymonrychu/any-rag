## any-rag pull

Apply a remote's changes of a collection to the local database (the remote wins)

### Synopsis

Apply a remote's changes of a collection to the local database (the remote wins).

Only the changes since the last sync with that remote (and the tenant its
credentials map to) are sent; the cursor is kept in the local database and
moves only past applied and skipped documents. A push reports a conflict for
a document changed on the remote since this instance last had it: --force
overwrites it, --skip leaves it and moves on. A pull receives only the
documents the remote lets the credentials read. --dry-run reports what would
change. After a 410 (tombstones newer than the cursor were collected), run
again with --full: a full pull re-reads the remote's feed and deletes the local
copies of documents earlier pulls from that remote (and remote subject) wrote
that the feed no longer carries; local writes and other remotes' documents
stay. --full therefore mirrors the remote: it also removes local copies the
remote principal lost read access to, so run it with --dry-run first. It
fails when a copy cannot be removed. A full push re-sends every document but
cannot send deletes collected here. The token is remote.token (ANY_RAG_REMOTE__TOKEN) or the cached
login; remote.token is sent only to remote.url when that is set.

```
any-rag pull --collection <name> [--remote <url>] [flags]
```

### Options

```
      --collection string   collection to sync (required)
      --dry-run             report what would change, write nothing, keep the cursor
      --full                read the feed from its start (after a 410); a pull mirrors the remote and removes local copies it no longer returns (try --dry-run first)
  -h, --help                help for pull
  -o, --output string       output format: text or json (default "text")
      --remote string       remote any-rag URL (default remote.url)
      --skip                leave conflicting and forbidden documents and move the cursor past them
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

