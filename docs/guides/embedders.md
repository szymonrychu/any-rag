# Guide: embedders

An embedder turns text into vectors. Embedders are named under `embedders:`, and each collection names one. Keys: [config reference](../reference/config.md).

## Local model

`kind: local` runs a MiniLM model in-process, with no API and no key:

```yaml
embedders:
  minilm:
    kind: local
    model: sentence-transformers/all-MiniLM-L6-v2
```

`any-rag models pull` downloads the model into `models.cache_dir` (the user cache directory by default), verified against pinned checksums; `any-rag models list` shows what is known. The container image has it baked in.

## OpenAI-compatible API

`kind: openai` calls any server speaking the OpenAI embeddings API (hosted, or a self-hosted one such as a vLLM or Ollama gateway):

```yaml
embedders:
  api:
    kind: openai
    base_url: https://embeddings.example.com/v1
    model: text-embedding-3-small
    dimensions: 1536
    api_key: ${EMBEDDINGS_API_KEY}
```

`dimensions` is required: it is part of the space identity and every response vector is checked against it. Never write the key in the file; reference an environment variable. Tuning: `batch_size` (texts per request), `batch_chars` (characters per request, default 24000; a longer text is sent alone), `concurrency` (batches in flight), `max_tokens` (default 8000), `extra_body` (merged into each request, for example to ask the API for fewer dimensions). Rate limits (429) and 5xx answers are retried with backoff.

`max_tokens` counts 3 bytes a token. For a server that takes N tokens, with a byte-level tokenizer set N/3 minus a small margin for special tokens. A text the server still refuses for its length is cut into smaller windows.

## Spaces and changing the model

The embedding space is the hash of provider, model, revision, dimensions, `normalise`, `doc_prefix`, `query_prefix` and `extra_body`. Vectors of different spaces are never compared. Changing any of those on a collection's embedder re-embeds it in the background (vectors of the old space are never mixed in). Changing `base_url`, `api_key`, `batch_size` or `concurrency` does not change the space. Models that need instruction prefixes (E5, BGE) take them from `doc_prefix` and `query_prefix`.

## Several collections

Each collection has one embedder, so one service can mix a cheap local model for notes and an API model for a handbook. A search over several collections fuses one ranked list per space plus the full-text list.
