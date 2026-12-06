#!/usr/bin/env bash
# Compose check: the file renders in both modes, `up` serves /readyz, and the
# profile postgres run ingests and searches. Usage: scripts/check-compose.sh IMAGE
set -euo pipefail

image=${1:?usage: check-compose.sh IMAGE}
export ANY_RAG_IMAGE=$image ANY_RAG_PORT=${PORT:-18081}
base=http://127.0.0.1:$ANY_RAG_PORT
project=any-rag-compose-$$
dc() { docker compose -p "$project" "$@"; }
trap 'dc --profile postgres logs --tail 40 2>&1 || true; dc --profile postgres down -v >/dev/null 2>&1 || true' EXIT

# AC30: exactly one compose file in the repository.
n=$(git ls-files | grep -Ec '(^|/)(docker-)?compose[^/]*\.ya?ml$' || true)
[ "$n" = 1 ] || { echo "want exactly one compose file, found $n" >&2; exit 1; }

dc config -q
dc --profile postgres config -q

ready() {
  for _ in $(seq 1 90); do
    curl -fsS "$base/readyz" >/dev/null 2>&1 && return 0
    sleep 1
  done
  curl -fsS "$base/readyz" >/dev/null
}

echo "== default: sqlite"
dc up -d
ready
scripts/ingest-search.sh "$base"
dc down -v

echo "== profile postgres"
ANY_RAG_DATABASE__DRIVER=postgres \
ANY_RAG_DATABASE__URL='postgres://postgres@postgres:5432/anyrag?sslmode=disable' \
  dc --profile postgres up -d
ready
scripts/ingest-search.sh "$base"
echo "compose ok: $image"
