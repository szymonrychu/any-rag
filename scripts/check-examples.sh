#!/usr/bin/env bash
# Fails when a config example does not pass `config validate`: every
# examples/*/.any-rag/*.yaml and examples/*/*.yaml, run from its own directory (relative database paths), and
# the config the chart renders from examples/kubernetes/values.yaml (extracted
# from the ConfigMap, so the values example is validated as the pod would read it).
# Usage: scripts/check-examples.sh <any-rag binary>
set -euo pipefail
bin=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
cd "$(dirname "$0")/.."
n=0
for f in examples/*/.any-rag/*.yaml examples/*/*.yaml; do
  case "$f" in */values.yaml) continue ;; esac
  (d=$(dirname "$f"); d=${d%/.any-rag}; cd "$d" && "$bin" config validate --config "$(realpath "$OLDPWD/$f")" >/dev/null) || { echo "FAIL: $f" >&2; exit 1; }
  n=$((n + 1))
done
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
helm template rel charts/any-rag -f examples/kubernetes/values.yaml >"$tmp/rendered.yaml"
awk '/^  any-rag.yaml: \|$/{on=1; next} on && /^    /{sub(/^    /, ""); print; next} {on=0}' "$tmp/rendered.yaml" >"$tmp/any-rag.yaml"
[ -s "$tmp/any-rag.yaml" ] || { echo "FAIL: no config rendered from examples/kubernetes/values.yaml" >&2; exit 1; }
"$bin" config validate --config "$tmp/any-rag.yaml" >/dev/null || { echo "FAIL: examples/kubernetes/values.yaml" >&2; exit 1; }
echo "check-examples: $((n + 1)) examples validate" >&2
