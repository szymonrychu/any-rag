## any-rag ingest

Ingest markdown files, directories or globs; "-" reads one document from stdin

### Synopsis

Ingest markdown into a collection. A directory is walked for .md and .markdown
files and documents are named by their path below it; a file is named by its
base name; a glob is expanded here (so quoting it works on every OS) and
documents are named by their path below the glob's fixed directory prefix.
"-" reads stdin as the document named by --path.

```
any-rag ingest <path|glob|-> ... [flags]
```

### Options

```
      --collection string   target collection (required)
  -h, --help                help for ingest
      --path string         document path used for stdin (-) (default "stdin.md")
      --wait                wait until the documents are embedded (--wait=false only queues them) (default true)
```

### Options inherited from parent commands

```
      --config string         path to the config file (default: $ANY_RAG_CONFIG, ./any-rag.yaml, user config dir)
      --database-url string   database URL
      --log-format string     log format: text or json
      --log-level string      log level: debug, info, warn, error
  -o, --output string         output format: text or json (default "text")
```

### SEE ALSO

* [any-rag](any-rag.md)	 - RAG service, CLI and MCP server in a single binary

