#!/usr/bin/env bash
# Generates THIRD_PARTY_NOTICES/ for the release zips: the license text of every
# Go module linked into the binary (go-licenses) plus the vendored htmx and cytoscape.
# Usage: scripts/gen-notices.sh [OUTDIR]   (default THIRD_PARTY_NOTICES)
set -euo pipefail
cd "$(dirname "$0")/.."
out=${1:-THIRD_PARTY_NOTICES}
rm -rf "$out"
# Dependencies differ per platform, so collect every GOOS the goreleaser config builds
# (linux, darwin, windows) and merge them; go-licenses save needs a fresh dir per run.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$out"
for goos in linux darwin windows; do
  # segmentio/asm is MIT-0 with a license file go-licenses cannot detect (see mise licenses).
  GOOS=$goos go-licenses save ./cmd/... --ignore github.com/segmentio/asm --save_path="$tmp/$goos"
  (cd "$tmp/$goos" && find . -type f) | while read -r f; do [ -e "$out/$f" ] || { mkdir -p "$out/$(dirname "$f")" && cp "$tmp/$goos/$f" "$out/$f"; }; done
done
# At least one Go module license must exist before htmx is added.
test -n "$(find "$out" -type f -name 'LICENSE*' | head -n 1)" || { echo "no Go module licenses generated" >&2; exit 1; }
mkdir -p "$out/htmx"
cp internal/web/static/htmx.LICENSE "$out/htmx/LICENSE"
mkdir -p "$out/cytoscape"
cp internal/web/static/cytoscape.LICENSE "$out/cytoscape/LICENSE"
for m in layout-base cose-base cytoscape-fcose; do
  mkdir -p "$out/$m"
  cp "internal/web/static/$m.LICENSE" "$out/$m/LICENSE"
done
mkdir -p "$out/fonts"
cp internal/web/static/fonts/inter.LICENSE internal/web/static/fonts/jetbrains-mono.LICENSE "$out/fonts/"
cat >"$out/README.txt" <<'TXT'
Third-party notices for any-rag.

Each directory holds the license texts of a Go module linked into the binary.
htmx/ is the vendored htmx script served by the web UI.
cytoscape/ is the vendored cytoscape.js graph library served by the web UI.
layout-base/, cose-base/ and cytoscape-fcose/ are the vendored fcose graph layout served by the web UI.
fonts/ holds the licenses of the Inter and JetBrains Mono fonts served by the web UI.
TXT
