# Memory

Non-obvious decisions, newest last. Each entry: date, decision, why.

- 2026-12-05: CI installs tools through jdx/mise-action and runs mise tasks, so local and CI toolchains match (one pin in mise.toml).
- 2026-12-05: gitleaks runs as the pinned CLI from mise, not gitleaks-action, which needs a license key for organisations.
- 2026-12-05: Version defaults come from runtime/debug.ReadBuildInfo when ldflags are absent, so `go install` builds report something useful.
- 2026-12-05: Chunk hash is sha256 of heading path + "\n\n" + text (Q7), so renaming a heading re-embeds its section. Heading path is plain titles joined by " > ". Normalisation (LF, NFC, trailing whitespace trimmed) runs before parsing, so chunk offsets refer to the normalised source; hard-break trailing spaces are dropped by design.
- 2026-12-05: Markdown parsing uses goldmark v1 (not v2: no table or front matter extensions yet); front matter is split off by hand and decoded with yaml.v3, and the body is parsed separately with offsets rebased.
- 2026-12-05: `.gitattributes` forces LF checkout (`* text=auto eol=lf`): on Windows autocrlf turned the golden files into CRLF and every golden comparison failed, while the chunker itself was fine (it normalises CRLF first; offsets deliberately refer to the normalised source so they are identical on every platform). A front matter block without a closing fence is body, not an error. Heading titles resolve entities and backslash escapes.
- 2026-12-05: Front matter must be a YAML mapping (or empty). A leading "---" block that is a scalar or list (e.g. a thematic break then text) is body, not an error; only invalid YAML errors. Fenced code nested in a list item keeps its fence lines in the item chunk and offsets. List items and HTML blocks inside a block quote are quote chunks. A leading UTF-8 BOM is stripped in Normalize. HTML chunk offsets point at the raw block, text is tag-stripped.
- 2026-12-05: List item and table chunks are raw source lines (the offset slice equals Text), so continuation lines inside quotes keep their "> " markers and nested items keep their indentation; chunk_hash therefore changes with indentation or quote syntax. Accepted because Text must equal the source slice for highlighting.
- 2026-12-05: Only ENV names containing `__` are config keys (`ANY_RAG_LOG__LEVEL`); `ANY_RAG_CONFIG` and names used only as `${ANY_RAG_X}` sources stay out of strict decoding, which would otherwise reject them as unknown keys.
- 2026-12-05: `${VAR:-default}` uses the default when VAR is unset or empty; plain `${VAR}` of an unset var expands to empty. Expansion runs on YAML string values only, never on ENV or flag values.
- 2026-12-05: Flags are loaded by a flag-name to key table (`config.FlagKeys`) from changed flags only, not a generic posflag provider, so `--config` never becomes a config key.
- 2026-12-05: Unknown `ANY_RAG_*` names without `__` (typos like ANY_RAG_LOG_LEVEL) log a warning naming the variable, never its value; ANY_RAG_CONFIG, ANY_RAG_UI_SESSION_KEY and names referenced as `${VAR}` in the config file are exempt.
- 2026-12-05: ENV keys are lowercased, so embedder names must match `[a-z0-9_-]` (validated) instead of adding case-preserving key parsing. ENV still cannot address hyphenated embedder or collection names or list items (shell variable names cannot contain `-` and have no index syntax); use YAML for those.
- 2026-12-05: `config show` masks every `extra_body` leaf (keys kept) and URL passwords in database, remote and embedder base URLs, since extra_body often carries auth tokens.
