# Changelog

## Unreleased

- Repo scaffold: Apache-2.0 license, mise tasks, golangci-lint, gitleaks, CI, `any-rag version`.
- Markdown chunker (`internal/markdown`): goldmark v1 with GFM tables and YAML front matter, heading path, offsets, normalisation and `chunk_hash`. List item and table chunks use line-based extents (raw source lines, offset slice equals text).
- Config core: typed `Config`, layered loading (defaults, YAML, ENV with `__`, flags), `${VAR}` expansion, strict decoding without weak typing, full unknown-key paths, `Load` returns ignored ANY_RAG_* names, validation (exit 78), lowercase embedder and collection names, `config validate` and `config show`, stderr logger.
- Config redaction: `config show` masks structurally (whole URL userinfo, also in opaque URLs, every query value, fragment, extra_body values; keyword DSNs reduced to their keys); output is rebuilt from non-secret parts, never copied.
