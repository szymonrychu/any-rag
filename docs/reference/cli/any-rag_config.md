## any-rag config

Inspect the effective configuration

### Options

```
  -h, --help   help for config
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
* [any-rag config schema](any-rag_config_schema.md)	 - Print the JSON Schema of the configuration
* [any-rag config show](any-rag_config_show.md)	 - Print the effective configuration with secrets redacted
* [any-rag config validate](any-rag_config_validate.md)	 - Load and validate the configuration (exit 78 when invalid)

