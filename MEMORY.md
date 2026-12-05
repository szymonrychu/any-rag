# Memory

Non-obvious decisions, newest last. Each entry: date, decision, why.

- 2026-12-05: CI installs tools through jdx/mise-action and runs mise tasks, so local and CI toolchains match (one pin in mise.toml).
- 2026-12-05: gitleaks runs as the pinned CLI from mise, not gitleaks-action, which needs a license key for organisations.
- 2026-12-05: Version defaults come from runtime/debug.ReadBuildInfo when ldflags are absent, so `go install` builds report something useful.
