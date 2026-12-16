#!/usr/bin/env bash
# Chart check (AC31): exactly one chart, lint and template pass for the default
# and the Postgres+Ingress values, the chart renders no Secret object, and the
# guards refuse unsafe combinations. Needs helm only (no cluster).
set -euo pipefail

chart=charts/any-rag
pg=$chart/ci/postgres-ingress-values.yaml
# The acceptance is literal: bare default values (no --set) and the Postgres+Ingress values.
base="--set insecure=true"

n=$(git ls-files | grep -Ec '(^|/)Chart\.yaml$' || true)
[ "$n" = 1 ] || { echo "want exactly one chart, found $n" >&2; exit 1; }

for args in "" "-f $pg" "-f examples/kubernetes/values.yaml"; do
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
grep -q 'args: \[migrate,' <<<"$out" || { echo "postgres values rendered no migrate initContainer" >&2; exit 1; }
out=$(helm template rel $chart -f $pg --set migrate.enabled=false)
! grep -q 'initContainers:' <<<"$out" || { echo "migrate.enabled=false still renders the initContainer" >&2; exit 1; }
out=$(helm template rel $chart)
! grep -q 'initContainers:' <<<"$out" || { echo "sqlite renders a migrate initContainer" >&2; exit 1; }

out=$(helm template rel $chart --set metrics.scrapeAnnotations=true --set metrics.serviceMonitor.enabled=true)
grep -q 'prometheus.io/path: /metrics' <<<"$out" || { echo "scrape annotations missing" >&2; exit 1; }
grep -q '^kind: ServiceMonitor$' <<<"$out" || { echo "serviceMonitor.enabled rendered no ServiceMonitor" >&2; exit 1; }
out=$(helm template rel $chart)
! grep -qE 'prometheus.io/|^kind: ServiceMonitor$' <<<"$out" || { echo "metrics toggles are not off by default" >&2; exit 1; }

must_fail() {
  if helm template rel $chart $base "$@" >/dev/null 2>&1; then
    echo "expected failure: $*" >&2
    exit 1
  fi
}
must_fail --set ingress.enabled=true
must_fail --set database.driver=postgres
must_fail --set replicaCount=2
must_fail --set unknown=1
must_fail --set config.ui.session_ttl=soon
must_fail --set config.ui.session_ttl=h
helm template rel $chart $base --set config.ui.session_ttl=300000ms >/dev/null 2>&1 || { echo "config.ui.session_ttl=300000ms must render" >&2; exit 1; }
helm template rel $chart $base --set config.ui.session_ttl=.5h >/dev/null 2>&1 || { echo "config.ui.session_ttl=.5h must render" >&2; exit 1; }
helm template rel $chart $base --set config.ui.session_ttl=1h30m >/dev/null 2>&1 || { echo "config.ui.session_ttl=1h30m must render" >&2; exit 1; }
helm template rel $chart $base --set config.ui.session_ttl=+8h >/dev/null 2>&1 || { echo "config.ui.session_ttl=+8h must render" >&2; exit 1; }
helm template rel $chart $base --set-json config.ui.session_ttl=28800000000000 >/dev/null 2>&1 || { echo "integer config.ui.session_ttl must render" >&2; exit 1; }
echo "chart ok"
