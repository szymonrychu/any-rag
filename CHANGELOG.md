# Changelog

## Unreleased

- Repo scaffold: Apache-2.0 license, mise tasks, golangci-lint, gitleaks, CI, `any-rag version`.
- Markdown chunker (`internal/markdown`): goldmark v1 with GFM tables and YAML front matter, heading path, offsets, normalisation and `chunk_hash`. List item and table chunks use line-based extents (raw source lines, offset slice equals text).
- Config core: typed `Config`, layered loading (defaults, YAML, ENV with `__`, flags), `${VAR}` expansion, strict decoding, validation (exit 78), `config validate` and `config show` with secret redaction, stderr logger.
- Config: warn on ignored ANY_RAG_* env names, require lowercase embedder and collection names, mask extra_body and URLs in `config show`.
- Config: `config show` masks structurally (whole URL userinfo, every query value, fragment, libpq secret keys), strict decoding without weak typing, `Load` returns ignored ENV names, unknown-key paths for map entries.
