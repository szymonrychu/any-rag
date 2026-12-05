# Changelog

## Unreleased

- Repo scaffold: Apache-2.0 license, mise tasks, golangci-lint, gitleaks, CI, `any-rag version`.
- Markdown chunker (`internal/markdown`): goldmark v1 with GFM tables and YAML front matter, heading path, offsets, normalisation and `chunk_hash`. List item and table chunks use line-based extents (raw source lines, offset slice equals text).
- Config core: typed `Config`, layered loading (defaults, YAML, ENV with `__`, flags), `${VAR}` expansion, strict decoding without weak typing, full unknown-key paths, `Load` returns ignored ANY_RAG_* names, validation (exit 78), lowercase embedder and collection names, `config validate` and `config show`, stderr logger.
- Config redaction: `config show` rebuilds URLs from a whitelist: only scheme and host are shown, userinfo, path, query and fragment become `***`, anything else is `***`; extra_body values are masked.
- Streaming splitter (`markdown.Stream`) buffers input, lets goldmark find top-level block boundaries (emitting all but the last block of each buffer, 4 MiB cap per block) and carries the heading stack, ordinals and offsets across them; `Parse` now runs on it. `Chunk.Windows` splits long embed text into overlapping token-estimated windows.
- Embedders (`internal/embed`): `Embedder` interface, embedding-space key, registry from config, OpenAI-compatible HTTP client with batching, bounded concurrency, retry/backoff on 429/5xx (honours Retry-After), `extra_body`, prefixes and optional normalisation. New embedder config keys: `concurrency`, `doc_prefix`, `query_prefix`, `normalise`, `revision` (all but `concurrency` are part of the space identity, as is a hash of `extra_body`). `dimensions` > 0 is now validated for openai embedders.
- Generated references: `tools/gendocs` writes `docs/reference/config.schema.json`, `config.md` (key, ENV, type, default, description, redacted fields) and the cobra CLI reference; `mise run docs:gen`; CI fails on a stale reference; `any-rag config schema` prints the schema.
- Config redaction: `redactURL` now detects a fragment from the raw text (a bare trailing `#` is masked as `#***`); the redaction fuzz test also covers fragments.
- Config schema: no key is required (strict decoding fills defaults), durations accept a Go duration string or integer nanoseconds, enums and defaults are emitted; `config.md` lists the redacted fields as derived from `Config.Redacted`; comment extraction is OS independent.
