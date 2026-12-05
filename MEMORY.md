# Memory

Non-obvious decisions, newest last. Each entry: date, decision, why.

- 2026-12-05: CI installs tools through jdx/mise-action and runs mise tasks, so local and CI toolchains match (one pin in mise.toml).
- 2026-12-05: gitleaks runs as the pinned CLI from mise, not gitleaks-action, which needs a license key for organisations.
- 2026-12-05: Version defaults come from runtime/debug.ReadBuildInfo when ldflags are absent, so `go install` builds report something useful.
- 2026-12-05: Chunk hash is sha256 of heading path + "\n\n" + text (Q7), so renaming a heading re-embeds its section. Heading path is plain titles joined by " > ". Normalisation (LF, NFC, trailing whitespace trimmed) runs before parsing, so chunk offsets refer to the normalised source; hard-break trailing spaces are dropped by design.
- 2026-12-05: Markdown parsing uses goldmark v1 (not v2: no table or front matter extensions yet); front matter is split off by hand and decoded with yaml.v3, and the body is parsed separately with offsets rebased.
