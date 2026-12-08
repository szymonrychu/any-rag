# Local CLI

One process per command, a SQLite file, the MiniLM embedder in-process, no server and no auth. Config: [`examples/local-cli/.any-rag/config.yaml`](../../examples/local-cli/.any-rag/config.yaml). The binary reads `.any-rag/config.yaml` and `.any-rag/*.config.yaml` from `$HOME` down to the working directory, `$ANY_RAG_DIR`, then `--config` or `$ANY_RAG_CONFIG` (see the [config reference](../reference/config.md)).

```sh ci
cd examples/local-cli
any-rag models pull
any-rag config validate
any-rag ingest notes --collection notes
any-rag search "how are hits cited" --collection notes
```

`-o json` prints machine-readable output, `--methods lexical` skips the vector side. Every command is in the [CLI reference](../reference/cli/any-rag.md); the longer walk-through is the [quickstart](../quickstart/local-cli.md).
