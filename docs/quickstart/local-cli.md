# Quickstart: local CLI

One binary, one SQLite file, no server. The embedder runs in-process (MiniLM, about 90 MB, downloaded once).

Install `any-rag` (see the README) and use the example config:

```sh ci
cd examples/local-cli
any-rag models pull
any-rag config validate
```

The config declares the collection `notes`; it is created on first use. Ingest the sample notes and search:

```sh ci
any-rag ingest notes --collection notes
any-rag search "how are hits cited" --collection notes
any-rag collections list
any-rag jobs list
```

Each hit prints a score, `collection/path:first-last` line range and snippet. Use `-o json` for scripts, `--methods lexical` to skip the vector side, and `any-rag get notes/hello.md` for a document's metadata.

Next: [MCP over stdio](mcp-stdio.md), [concepts](../concepts.md). Every flag is in the [CLI reference](../reference/cli/any-rag.md).
