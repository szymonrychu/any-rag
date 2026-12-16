## any-rag mcp

Run the MCP server over stdio (proxies to the remote when remote.url is set)

### Synopsis

Serve the MCP tools over stdin and stdout for a local MCP client.

Stdout carries only MCP messages: logs go to stderr. With remote.url set every tool call is an API call to the remote, with the token from ANY_RAG_REMOTE__TOKEN or, without it, the login of 'any-rag login' (refreshed on use; without a valid login each call answers 'login required' and a new login is picked up without a restart); otherwise the tools use the local database and the local principal.

```
any-rag mcp [flags]
```

### Options

```
  -h, --help   help for mcp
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

