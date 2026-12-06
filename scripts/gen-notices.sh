#!/usr/bin/env bash
# Generates THIRD_PARTY_NOTICES/ for the release zips: the license text of every
# Go module linked into the binary (go-licenses) plus the vendored htmx.
# Usage: scripts/gen-notices.sh [OUTDIR]   (default THIRD_PARTY_NOTICES)
set -euo pipefail
cd "$(dirname "$0")/.."
out=${1:-THIRD_PARTY_NOTICES}
rm -rf "$out"
# segmentio/asm is MIT-0 with a license file go-licenses cannot detect (see mise licenses).
go-licenses save ./cmd/... --ignore github.com/segmentio/asm --save_path="$out"
mkdir -p "$out/htmx"
cp internal/web/static/htmx.LICENSE "$out/htmx/LICENSE"
cat >"$out/README.txt" <<'TXT'
Third-party notices for any-rag.

Each directory holds the license texts of a Go module linked into the binary.
htmx/ is the vendored htmx script served by the web UI.
TXT
test -n "$(find "$out" -type f -name 'LICENSE*' | head -n 1)" || { echo "no license files generated" >&2; exit 1; }
