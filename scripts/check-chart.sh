#!/usr/bin/env bash
# Chart check (AC31): exactly one chart, lint and template pass for the default
# and the Postgres+Ingress values, the chart renders no Secret object, and the
# guards refuse unsafe combinations. Needs helm only (no cluster).
set -euo pipefail

chart=charts/any-rag
pg=$chart/ci/postgres-ingress-values.yaml
# A checkout has appVersion 0.0.0 and no auth: the trial base sets a tag and insecure.
base="--set image.tag=0.1.0 --set insecure=true"

n=$(git ls-files | grep -Ec '(^|/)Chart\.yaml$' || true)
[ "$n" = 1 ] || { echo "want exactly one chart, found $n" >&2; exit 1; }

for args in "$base" "-f $pg"; do
  # shellcheck disable=SC2086
  helm lint --strict $chart $args
  # shellcheck disable=SC2086
  out=$(helm template rel $chart $args)
  if grep -q '^kind: Secret$' <<<"$out"; then
    echo "chart renders a Secret; secrets are referenced by name only" >&2
    exit 1
  fi
done

out=$(helm template rel $chart -f $pg)
grep -q '^kind: Ingress$' <<<"$out" || { echo "ingress values rendered no Ingress" >&2; exit 1; }
grep -q 'secretKeyRef' <<<"$out" || { echo "postgres values reference no Secret" >&2; exit 1; }
grep -q 'path: /readyz' <<<"$out" || { echo "readiness probe missing" >&2; exit 1; }

must_fail() {
  if helm template rel $chart $base "$@" >/dev/null 2>&1; then
    echo "expected failure: $*" >&2
    exit 1
  fi
}
must_fail --set ingress.enabled=true
# defaults: no image tag, then no auth
helm template rel $chart >/dev/null 2>&1 && { echo "default install must fail closed" >&2; exit 1; }
helm template rel $chart --set image.tag=0.1.0 >/dev/null 2>&1 && { echo "no issuer and no insecure must fail" >&2; exit 1; }
must_fail --set database.driver=postgres
must_fail --set replicaCount=2
must_fail --set unknown=1
echo "chart ok"
