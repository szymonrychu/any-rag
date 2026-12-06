#!/usr/bin/env bash
# Ingest one document into collection docs of a running service and find it with
# a search. Usage: scripts/ingest-search.sh BASE_URL
set -euo pipefail

base=${1:?usage: ingest-search.sh BASE_URL}
resp=$(curl -fsS -X POST -H 'Content-Type: text/markdown' --data-binary $'# Smoke\n\nThe quick brown fox jumps over the lazy dog.\n' \
  "$base/api/v1/collections/docs/documents?path=smoke.md")
job=$(printf '%s' "$resp" | jq -r '.job_ids[0]')

for _ in $(seq 1 120); do
  status=$(curl -fsS "$base/api/v1/jobs/$job" | jq -r .status)
  [ "$status" = done ] && break
  case $status in failed|dead) echo "job $job: $status" >&2; exit 1 ;; esac
  sleep 1
done
[ "$status" = done ] || { echo "job $job did not finish: $status" >&2; exit 1; }

hits=$(curl -fsS -X POST -H 'Content-Type: application/json' \
  -d '{"query":"fox jumps","collections":["docs"],"limit":3}' "$base/api/v1/search")
printf '%s' "$hits" | jq -e 'map(select(.path == "smoke.md")) | length > 0' >/dev/null
echo "ingest and search ok: $base"
