#!/usr/bin/env bash
# Fails when a relative Markdown link in README.md or docs/ points at a file
# or directory that does not exist. External (scheme:) and pure #anchor links
# are not fetched, so the check needs no network.
# Usage: scripts/check-links.sh   (from anywhere)
set -euo pipefail
cd "$(dirname "$0")/.."
bad=0
while IFS= read -r md; do
  dir=$(dirname "$md")
  while IFS= read -r target; do
    target=${target%%#*}
    case "$target" in '' | *:*) continue ;; esac
    if [ ! -e "$dir/$target" ]; then
      echo "$md: broken link: $target" >&2
      bad=1
    fi
  done < <(grep -oE '\]\([^) ]+\)' "$md" | sed -E 's/^\]\(//; s/\)$//')
done < <(find README.md docs -name '*.md' | sort)
exit "$bad"
