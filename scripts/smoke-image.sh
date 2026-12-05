#!/usr/bin/env bash
# Container smoke test: run the image, wait for /readyz, ingest one document
# and find it again with a search, with the model download path disabled. Usage: scripts/smoke-image.sh IMAGE
set -euo pipefail

image=${1:?usage: smoke-image.sh IMAGE}
port=${PORT:-18080}
dir=$(mktemp -d)
name=any-rag-smoke-$$
trap 'docker logs "$name" 2>&1 | tail -n 40 || true; docker rm -f "$name" >/dev/null 2>&1 || true; rm -rf "$dir"' EXIT

cat >"$dir/config.yaml" <<'YAML'
embedders:
  mini:
    kind: local
    model: sentence-transformers/all-MiniLM-L6-v2
collections:
  - name: docs
    embedder: mini
# The image grants nobody write access by default. The local principal is
# trusted with all groups (AllGroups), so it matches any rule; the rule is still
# required because writes need a matching rule. It grants read/write on the
# docs collection only.
access:
  rules:
    - collection: docs
      path: "**"
      read: [users]
      write: [users]
YAML
chmod 0644 "$dir/config.yaml"

# Prove the model is baked in: with no network at all, the cache must already
# list it as pulled (a missing model would need a download).
list=$(docker run --rm --network none "$image" models list)
printf '%s\n' "$list"
printf '%s' "$list" | grep -q pulled
! printf '%s' "$list" | grep -q missing

# (serve never downloads a model, so the check above is the bake proof.)
# The image refuses a non-loopback bind without auth unless told otherwise;
# the published port is bound to the host loopback only.
docker run -d --name "$name" -p "127.0.0.1:$port:8080" -v "$dir/config.yaml:/etc/any-rag.yaml:ro" \
  "$image" serve --config /etc/any-rag.yaml --listen 0.0.0.0:8080 --insecure >/dev/null

base=http://127.0.0.1:$port
for _ in $(seq 1 60); do
  curl -fsS "$base/readyz" >/dev/null 2>&1 && break
  sleep 1
done
curl -fsS "$base/readyz" >/dev/null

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
echo "smoke ok: $image"
