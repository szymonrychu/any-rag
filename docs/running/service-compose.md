# Service via compose

The root [`docker-compose.yml`](../../docker-compose.yml) runs the release image as `any-rag serve` (API, MCP, web UI and worker) on port 8080, published on loopback only, with SQLite on a volume. It mounts [`deploy/any-rag.yaml`](../../deploy/any-rag.yaml); [`examples/service/.any-rag/config.yaml`](../../examples/service/.any-rag/config.yaml) is the same config with comments.

```sh
docker compose up -d
curl -sf --retry 30 --retry-delay 1 --retry-connrefused --retry-all-errors http://127.0.0.1:8080/readyz
```

The image tag defaults to `latest`; set `ANY_RAG_IMAGE` to an `X.Y.Z` tag (or a local build) to pin a version, and `ANY_RAG_PORT` for another host port. The service runs with `--insecure`, acceptable only because the port is on loopback: for anything shared set `auth.oidc.issuer` and `server.public_url` ([OIDC guide](../guides/oidc-and-access.md)) and put TLS in front.

The profile `postgres` adds a pgvector Postgres:

```sh
ANY_RAG_DATABASE__DRIVER=postgres \
ANY_RAG_DATABASE__URL='postgres://postgres@postgres:5432/anyrag?sslmode=disable' \
docker compose --profile postgres up -d
```

That database uses trust authentication (no password) and publishes no port: local and development use only, never production.

Metrics are at `http://127.0.0.1:8080/metrics` ([Monitoring](../guides/operations.md#monitoring)). Add documents through the API or a [remote client](remote-client.md) pointed at `http://127.0.0.1:8080`. CI runs `mise run check:compose IMAGE` on the snapshot image: `/readyz`, one ingest and search, on SQLite and on the postgres profile.
