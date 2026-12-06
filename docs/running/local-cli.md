# Local CLI

One process per command, a SQLite file, the MiniLM embedder in-process, no server and no auth. Config: [`examples/local-cli/any-rag.yaml`](../../examples/local-cli/any-rag.yaml). The binary reads `--config`, `$ANY_RAG_CONFIG` or `./any-rag.yaml`.

```sh ci
cd examples/local-cli
any-rag models pull
any-rag config validate
any-rag ingest notes --collection notes
any-rag search "how are hits cited" --collection notes
```

`-o json` prints machine-readable output, `--methods lexical` skips the vector side. Every command is in the [CLI reference](../reference/cli/any-rag.md); the longer walk-through is the [quickstart](../quickstart/local-cli.md).
