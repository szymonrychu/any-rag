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
public='github.com|www.apache.org|json-schema.org|huggingface.co'
hosts=$(git ls-files -z -- . ':!internal/web/static/' | xargs -0 grep -IhoE 'https?://[^][[:space:]"'"'"'<>()`]+' |
  sed -E 's#^https?://##; s#[/?\#].*##; s#.*@##; s#[^A-Za-z0-9.-].*##' | sort -u)
for h in $hosts; do
  case $h in
    localhost | 127.0.0.1 | 0.0.0.0 | example.com | *.example.com | *.invalid) ;;
    *) printf '%s\n' "$h" | grep -qxE "$public" || bad "host $h is neither an example domain nor an allowed public site" ;;
  esac
done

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
