# Running any-rag

One binary, seven ways to run it. Pick a mode; each page has a runnable command and a validated config under [`examples/`](../../examples).

| Mode | Page | Config example |
|------|------|----------------|
| Local CLI | [local-cli.md](local-cli.md) | [examples/local-cli](../../examples/local-cli/.any-rag/config.yaml) |
| Service via compose | [service-compose.md](service-compose.md) | [examples/service](../../examples/service/.any-rag/config.yaml) |
| Kubernetes via the chart | [kubernetes.md](kubernetes.md) | [examples/kubernetes](../../examples/kubernetes/values.yaml) |
| MCP over stdio | [mcp-stdio.md](mcp-stdio.md) | [examples/mcp-stdio](../../examples/mcp-stdio/.any-rag/config.yaml) |
| MCP over HTTP | [mcp-http.md](mcp-http.md) | [examples/mcp-http](../../examples/mcp-http/.any-rag/config.yaml) |
| Remote client | [remote-client.md](remote-client.md) | [examples/remote-client](../../examples/remote-client/.any-rag/config.yaml) |
| Web UI | [web-ui.md](web-ui.md) | [examples/web-ui](../../examples/web-ui/.any-rag/config.yaml) |

Get the binary first: [install from a release zip](install.md). Short first walk-throughs are in the [quickstarts](../quickstart/local-cli.md); the keys are in the [configuration reference](../reference/config.md).

CI runs `config validate` on every example (`mise run check:examples`) and the commands of these pages that need no external service. Compose and the chart need a container runtime or a cluster: CI checks the compose file against the snapshot image and renders the chart with the values example.
