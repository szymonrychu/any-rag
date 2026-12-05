# Changelog

## Unreleased

- Repo scaffold: Apache-2.0 license, mise tasks, golangci-lint, gitleaks, CI, `any-rag version`.
- Markdown chunker (`internal/markdown`): goldmark v1 with GFM tables and YAML front matter, heading path, offsets, normalisation and `chunk_hash`. List item and table chunks use line-based extents (raw source lines, offset slice equals text).
