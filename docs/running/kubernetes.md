# Kubernetes via the chart

[`charts/any-rag`](../../charts/any-rag) deploys one `any-rag serve`: Deployment, Service, ConfigMap with the YAML config, optional Ingress and SQLite volume. Values example: [`examples/kubernetes/values.yaml`](../../examples/kubernetes/values.yaml) (OIDC, external Postgres, TLS ingress). The chart never holds secret values: it references Secrets you create.

The chart defaults to `insecure: false`, and the server refuses a non-loopback listen without OIDC unless run with `--insecure`. So set `config.auth.oidc.issuer` (as the example does); with the bare defaults the chart renders but the pod exits at start. `insecure: true` is for a private trial only, and the chart refuses it together with an ingress.

Create the Secrets the example names, then install from the OCI registry (chart version and image tag both equal the release):

```sh
kubectl create secret generic any-rag-db --from-literal=url='postgres://anyrag:CHANGE_ME@db.example.com:5432/anyrag?sslmode=require'
kubectl create secret generic any-rag-ui --from-literal=session-key="$(openssl rand -hex 32)"
helm install any-rag oci://ghcr.io/szymonrychu/charts/any-rag --version 0.2.0 -f examples/kubernetes/values.yaml
```

From a checkout, install the chart directory and pin `image.tag` (the example does; a checkout chart otherwise defaults to its own appVersion):

```sh
helm install any-rag charts/any-rag -f examples/kubernetes/values.yaml --set image.tag=0.2.0
```

Replace the example.com hosts, the issuer and `CHANGE_ME`. A quick local look without an ingress: `kubectl port-forward svc/any-rag 8080:8080`, then `curl -s http://127.0.0.1:8080/readyz`. Scrape annotations and a ServiceMonitor are chart values, see [Monitoring](../guides/operations.md#monitoring). The Postgres needs the pgvector extension ([operations guide](../guides/operations.md)); SQLite (`database.driver: sqlite`, the default) fits one replica.

`mise run check:chart` lints and renders the chart in CI, and `mise run check:examples` renders this values file and validates the config it produces.
