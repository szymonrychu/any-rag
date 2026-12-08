## any-rag ingest

Ingest markdown files, directories or globs; "-" reads one document from stdin

### Synopsis

Ingest markdown into a collection. A directory is walked for .md and .markdown
files and documents are named by their path below it; a file is named by its
base name; a glob is expanded here (so quoting it works on every OS) and
documents are named by their path below the glob's fixed directory prefix.
"-" reads stdin as the document named by --path.

Ingest only adds and updates documents. Removing a file and re-running ingest
leaves its document in the database; remove it with "any-rag delete".

```
any-rag ingest <path|glob|-> ... [flags]
```

### Options

```
      --collection string           target collection (required)
  -h, --help                        help for ingest
      --internal-meta stringArray   set internal_meta key=value on every ingested document (repeatable)
      --link stringArray            link every ingested document to this existing <collection>/<path> (repeatable)
      --meta stringArray            set meta key=value on every ingested document (repeatable)
  -o, --output string               output format: text or json (default "text")
      --path string                 document path used for stdin (-) (default "stdin.md")
      --relation string             relation of the --link links: relates_to, builds_on, derived_from, contradicts, supersedes or see_also (default relates_to)
      --wait                        wait until the documents are embedded (--wait=false only queues them) (default true)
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

