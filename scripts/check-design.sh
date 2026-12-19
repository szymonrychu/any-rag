#!/usr/bin/env bash
set -euo pipefail

static=${1:-internal/web/static}
css=$static/app.css
js=$static/graph.js
bad=0

hex=$(awk '
  /design:colour:begin/ { skip = 1; next }
  /design:colour:end/ { skip = 0; next }
  !skip && /#[0-9a-fA-F]{3,8}([^0-9a-zA-Z_-]|$)/ { printf "%s:%d: %s\n", FILENAME, FNR, $0 }
' "$css")
if [ -n "$hex" ]; then
  echo "hex colour outside the colour block:" >&2
  printf '%s\n' "$hex" >&2
  bad=1
fi

px=$(grep -nE 'font-size:[[:space:]]*[0-9.]+px|font:[[:space:]]*[0-9.]+px' "$css" || true)
if [ -n "$px" ]; then
  echo "px font size in $css:" >&2
  printf '%s\n' "$px" >&2
  bad=1
fi

jsfont=$(grep -nE '"font-size"[[:space:]]*:[[:space:]]*[0-9]|font-size:[[:space:]]*[0-9.]+px' "$js" || true)
if [ -n "$jsfont" ]; then
  echo "literal font size in $js:" >&2
  printf '%s\n' "$jsfont" >&2
  bad=1
fi

exit "$bad"
