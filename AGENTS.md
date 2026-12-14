# any-rag agent instructions

Single Go binary: CLI, MCP server (stdio and streamable HTTP) and HTTP service for RAG over markdown.
Read `MEMORY.md` (decisions, with dates and reasons) before working. `ROADMAP.md` is human-owned: do not edit it.

## Layout

All packages are under `internal/` except `cmd/` and `tools/`.

- `cmd/any-rag`: main; maps errors to exit codes (78 config, 1 runtime, 2 usage)
- `internal/cli`: cobra commands; data commands call `rag.Service`
- `internal/config`: typed config, loaders, validation
- `internal/rag`: the `Service` interface (the one seam every frontend uses) and domain types
- `internal/engine`: local `Service` implementation
- `internal/store`, `store/sqlite`, `store/postgres`, `store/storetest`: persistence
- `internal/migrations`, `internal/markdown`, `internal/embed`, `internal/access`
- `internal/queue`, `internal/ingest`, `internal/search`, `internal/sync`
- `internal/auth`, `internal/api`, `internal/client`, `internal/mcpserver`, `internal/web`
- `internal/metrics`: Prometheus instruments of `serve` (nil-safe: local commands pass none)
- `internal/version`: build info injected via ldflags
- `tools/gendocs`: generates config schema and CLI reference docs
- `docs/reference`: the generated references; `embed.go` embeds `config.schema.json` for `config schema`

Dependency direction: `cli`, `api`, `mcpserver` depend on `rag` only (plus `config`, `auth`); `cli` imports `engine` only where a command runs the local engine itself: `openService`, the `admin` commands, `migrate`, `sync`, `serve` and `ui`; `web` depends on `rag`, `markdown` (rendering the stored text)
and `api` (only for `api.Authenticator`, `api.ProtectedResource` and `api.DefaultMaxUpload`; `rag.ErrUnauthenticated` comes from `rag`, so the UI has no auth path of its own);
`engine` and `client` implement `rag.Service`. Nothing outside `engine` imports `store`.

## Commands

    mise install          # toolchain and modules
    mise run test         # go test ./...
    mise run test:critical
    mise run test:race    # auth and api under -race (cgo on, needs a C compiler)
    mise run lint         # golangci-lint
    mise run fmt

Build with `CGO_ENABLED=0`. No Docker daemon is assumed locally: container-backed tests run in CI.

## Conventions

- TDD; test observable behaviour only, one test per behaviour, table-driven variants. No config-shape tests.
- No coupling to any orchestrator, cluster or other any-* internals; use example.com in examples.
- No em dashes, smart quotes, arrows or decorative Unicode. Plain hyphens and straight quotes.
- Conventional commit titles. Update `CHANGELOG.md` under `## Unreleased` and `MEMORY.md` for non-obvious decisions.
- Before each commit: `gitleaks git --pre-commit --staged --redact --no-banner`. Never skip hooks.
- Keep PRs at about 400 changed lines or fewer, excluding generated files.
- GitHub Actions are pinned by full commit SHA with a version comment.

## Releasing

No manual step. In a PR, add `## vX.Y.Z - date` as the newest CHANGELOG section (move the Unreleased notes into it) and merge. When ci passes on main, `.github/workflows/tag.yml` creates the annotated tag vX.Y.Z on that commit (nothing happens if the tag exists) and dispatches `release.yml`, which publishes. If the tag exists but has no GitHub release, the next tag.yml run dispatches release; a failed release is re-run with `gh workflow run release.yml --ref vX.Y.Z`. v0.2.0 already has a tag and a release, so merging the auto-tag workflow triggers nothing. Never tag by hand.
