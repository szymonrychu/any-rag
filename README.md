# any-rag

RAG service, CLI and MCP server in a single Go binary (any- family).

## What it is

RAG over markdown in one Go binary: a CLI, an MCP server (stdio and streamable HTTP), an HTTP API with a web UI, and a queue worker. Documents are split into paragraphs, embedded (in-process MiniLM or any OpenAI-compatible API) and searched by meaning, keyword and typed links between documents, with citations to path and line range. Storage is SQLite (a file) or Postgres with pgvector. Local and remote use share one command set, and a local collection can push to and pull from a remote.

## Installation

Build from source with Go (the module needs no cgo):

    go install github.com/szymonrychu/any-rag/cmd/any-rag@latest

Release zips and the container image `ghcr.io/szymonrychu/any-rag` are published with each release on GitHub Releases; see [install from a release zip](docs/running/install.md).

## Quickstart

Local CLI, from a checkout (the first run downloads the 90 MB embedding model):

    cd examples/local-cli
    any-rag models pull
    any-rag ingest notes --collection notes
    any-rag search "how are hits cited" --collection notes

Full walk-throughs: [local CLI](docs/quickstart/local-cli.md), [service and container](docs/quickstart/service.md), [MCP over stdio](docs/quickstart/mcp-stdio.md), [MCP over HTTP](docs/quickstart/mcp-http.md), [remote client](docs/quickstart/remote-client.md). One page per run mode (local CLI, compose, Kubernetes chart, MCP stdio and HTTP, remote client, web UI): [docs/running](docs/running/README.md).

## Examples

Each directory has its own validated config: [local-cli](examples/local-cli), [mcp-stdio](examples/mcp-stdio), [mcp-http](examples/mcp-http), [remote-client](examples/remote-client), [oidc](examples/oidc), [sync](examples/sync), [service](examples/service), [kubernetes](examples/kubernetes), [web-ui](examples/web-ui).

## Documentation

- [Concepts](docs/concepts.md): collections, paragraphs, spaces, jobs, links, the graph, meta and layered config
- Guides: [OIDC and access](docs/guides/oidc-and-access.md), [multitenancy](docs/guides/multitenancy.md), [sync](docs/guides/sync.md), [agents](docs/guides/agents.md), [any-sdd specs](docs/guides/any-sdd.md), [admin backup](docs/guides/admin-backup.md), [embedders](docs/guides/embedders.md), [operations](docs/guides/operations.md)
- [Configuration reference](docs/reference/config.md) and [JSON schema](docs/reference/config.schema.json)
- [CLI reference](docs/reference/cli/any-rag.md), [HTTP API (OpenAPI)](docs/reference/openapi.yaml)

## Development

    mise install
    mise run lint
    mise run test

## License

Apache-2.0, see [LICENSE](LICENSE).
