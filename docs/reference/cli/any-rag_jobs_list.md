## any-rag jobs list

List queue jobs

```
any-rag jobs list [flags]
```

### Options

```
  -h, --help            help for list
      --kind string     only jobs of this kind
      --limit int       maximum jobs (0 for the default)
      --status string   only jobs in this status (queued, running, done, failed, dead)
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

* [any-rag jobs](any-rag_jobs.md)	 - Inspect queue jobs

