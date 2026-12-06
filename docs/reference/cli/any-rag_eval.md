## any-rag eval

Score search against labelled queries: Recall@5/10/20, MRR@10, latency

### Synopsis

Run each query of a JSON-lines file ({"id","query","type","gold":[{"path","start_line","end_line"}]})
through the local engine in each mode and print Recall@5/10/20, MRR@10 and
p50/p95 latency per mode and query type. A hit is relevant when it has the
gold path and its line range overlaps a gold span; empty gold is a no-answer
query, only counted. --compare takes the --out file of an earlier run and
adds the mean change and paired bootstrap 95% CI per metric: a gain counts
only if the CI excludes 0.

```
any-rag eval -f cases.jsonl --collection <name> [flags]
```

### Options

```
      --collection string   collection to search (required)
      --compare string      an earlier --out file to compare against
  -f, --file string         cases file, JSON lines (required)
  -h, --help                help for eval
      --mode strings        search modes to run (default [hybrid,vector,lexical])
      --out string          also write the per-query scores as JSON to this file
  -o, --output string       output format: text or json (default "text")
```

### Options inherited from parent commands

```
      --config string         path to the config file (default: $ANY_RAG_CONFIG, ./any-rag.yaml, user config dir)
      --database-url string   database URL
      --log-format string     log format: text or json
      --log-level string      log level: debug, info, warn, error
```

### SEE ALSO

* [any-rag](any-rag.md)	 - RAG service, CLI and MCP server in a single binary

