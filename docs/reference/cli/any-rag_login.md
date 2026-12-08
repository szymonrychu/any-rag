## any-rag login

Sign in to the remote instance and cache the token

### Synopsis

Obtain a token for remote.url from the identity provider (auth.oidc.issuer, auth.oidc.client_id) and cache it, readable only by you, in the user config directory. The default is the device authorization grant, which works over SSH and without a browser; --browser uses a loopback redirect with PKCE. For CI set ANY_RAG_REMOTE__TOKEN instead.

```
any-rag login [flags]
```

### Options

```
      --browser   sign in through the browser (loopback redirect with PKCE)
      --device    sign in with the device authorization grant (the default)
  -h, --help      help for login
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

