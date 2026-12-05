#!/usr/bin/env bash
# Usage: docker image ls --format '{{.Repository}}:{{.Tag}}' | scripts/assert-snapshot-images.sh VERSION
# Asserts the snapshot built without a Docker Hub namespace or floating tags (all platforms)
# produced ghcr.io/szymonrychu/any-rag:VERSION and no other any-rag image.
set -euo pipefail
version=${1:?usage: assert-snapshot-images.sh VERSION}
want=ghcr.io/szymonrychu/any-rag
fail=0
refs=$(cat)

grep -qxF "$want:$version" <<<"$refs" || {
  echo "FAIL: expected image $want:$version was not built" >&2
  fail=1
}
while IFS= read -r ref; do
  [ -n "$ref" ] || continue
  repo=${ref%:*}
  tag=${ref##*:}
  case "$repo" in
    *any-rag) ;;
    *) continue ;;
  esac
  [ "$repo" = "$want" ] || { echo "FAIL: image outside $want leaked: $ref" >&2; fail=1; }
  [ "$tag" != latest ] || { echo "FAIL: floating latest tag leaked: $ref" >&2; fail=1; }
  if [[ "$tag" =~ ^[0-9]+\.[0-9]+$ ]]; then
    echo "FAIL: floating minor tag leaked: $ref" >&2
    fail=1
  fi
done <<<"$refs"
exit "$fail"
