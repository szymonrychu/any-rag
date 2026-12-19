#!/usr/bin/env bash
# Project hygiene gate (AC22, AC23, AC25): no URL host outside example
# domains, loopback and a short list of public sites; no module of the
# owner besides any-rag itself; README sections, project files, mise tasks
# and a released CHANGELOG heading exist; every action is pinned by SHA.
# Usage: scripts/check-hygiene.sh (from anywhere inside the repo)
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
fail=0
bad() { echo "hygiene: $*" >&2; fail=1; }

# AC23: hosts in tracked text files (the vendored htmx is upstream code).
# URLs and registry-style references (registry/path form) are both
# checked. github.com and the registries are limited to the owner paths this
# project uses; Go module paths in .go, go.mod and go.sum are covered by
# `go list -m all` below and the licenses job.
public='www.apache.org|json-schema.org|huggingface.co'
allowed_paths='github\.com/(szymonrychu/(any-rag|any-sdd)|gitleaks/gitleaks|google/go-licenses|segmentio/asm)|ghcr\.io/szymonrychu/(any-rag|charts)|docker\.io/example/|gcr\.io/distroless/'
tracked() { git ls-files -z -- . ':!internal/web/static/' ':!tools/browser/package-lock.json' "$@"; }
scan() { tracked "$@" | xargs -0 grep -IhoE "$pat" | sort -u; }
host_of() { sed -E 's#^https?://##; s#[/?\#].*##; s#.*@##; s#[^A-Za-z0-9.-].*##'; }
pat='https?://[^][[:space:]"'"'"'<>()`]+'
for h in $(scan | host_of | sort -u); do
  case $h in
    localhost | 127.0.0.1 | 0.0.0.0 | example.com | *.example.com | *.invalid | github.com | ghcr.io | docker.io | gcr.io) ;;
    *) printf '%s\n' "$h" | grep -qxE "$public" || bad "host $h is neither an example domain nor an allowed public site" ;;
  esac
done
# Registry-style references without a scheme, and owner paths on forges.
pat='(ghcr\.io|docker\.io|quay\.io|gcr\.io|public\.ecr\.aws|registry[A-Za-z0-9.-]*\.[a-z]+|github\.com)/[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)?'
for r in $(scan ':!*.go' ':!go.mod' ':!go.sum'); do
  printf '%s\n' "$r" | grep -qE "^($allowed_paths)" || bad "reference $r is not an allowed registry or owner path"
done

# AC22: no orchestrator, cluster-platform or any-* internals named in code,
# config keys, docs or tests. AGENTS.md states the rule itself and this
# script and the acceptance checklist name the pattern, so they are skipped.
forbidden='orchestrat|tatara|claude-code|any-mcp|agents-(orchestrator|common|webhook|schedule|history|usage|vault|mindmap|taskboard|matrix|app|boox|web|helmfile)'
hits=$(git grep -nIiE "$forbidden" -- . ':!internal/web/static/' ':!tools/browser/package-lock.json' ':!AGENTS.md' ':!scripts/check-hygiene.sh' ':!docs/release/v0.1.0-acceptance.md' || true)
[ -z "$hits" ] || bad "names of other systems (AC22): $hits"

# AC22: no module of the owner other than this one.
mod=$(go list -m)
others=$(go list -m all | awk '{print $1}' | grep -E '^github\.com/szymonrychu/' | grep -vx "$mod" || true)
[ -z "$others" ] || bad "depends on sibling modules: $others"

# AC25: README sections in order, project files, mise tasks, release headings.
want='What it is|Installation|Quickstart|Examples|Documentation|Development|License'
got=$(sed -n 's/^## //p' README.md | grep -xE "$want" | paste -sd'|' -)
[ "$got" = "$want" ] || bad "README sections are '$got', want '$want'"
for f in LICENSE AGENTS.md MEMORY.md ROADMAP.md CHANGELOG.md mise.toml; do
  [ -s "$f" ] || bad "$f missing"
done
for t in install test test:critical lint fmt; do
  grep -qE "^\[tasks\.\"?$t\"?\]" mise.toml || bad "mise task $t missing"
done
grep -qE '^## v[0-9]+\.[0-9]+\.[0-9]+( |$)' CHANGELOG.md || bad "CHANGELOG.md has no '## vX.Y.Z' section"

# AC25: actions pinned by a full commit SHA.
unpinned=$(grep -hE '^\s*-?\s*uses:' .github/workflows/*.yml | grep -vE '@[0-9a-f]{40}( |$)' || true)
[ -z "$unpinned" ] || bad "actions not pinned by SHA: $unpinned"

[ "$fail" = 0 ] && echo "hygiene ok"
exit "$fail"
