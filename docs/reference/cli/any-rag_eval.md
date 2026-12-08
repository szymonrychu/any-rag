## any-rag eval

Score search against labelled queries: Recall@5/10/20, MRR@10, latency

### Synopsis

Run each query of a JSON-lines file ({"id","query","type","gold":[{"path","start_line","end_line"}]})
through the local engine in each method set and print Recall@5/10/20, MRR@10 and
p50/p95 latency per method set and query type. A hit is relevant when it has the
gold path and its line range overlaps a gold span; empty gold is a no-answer
query, only counted. --compare takes the "-o json" output of an earlier run
and adds the mean change and paired bootstrap 95% CI per metric: a gain counts
only if the CI excludes 0.

```
any-rag eval -f cases.jsonl --collection <name> [flags]
```

### Options

```
      --collection string   collection to search (required)
      --compare string      the -o json output of an earlier run to compare against
  -f, --file string         cases file, JSON lines (required)
  -h, --help                help for eval
      --methods strings     method sets to run, each a +-joined set of vector, lexical, graph (default [vector+lexical,vector,lexical])
  -o, --output string       output format: text or json (default "text")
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

