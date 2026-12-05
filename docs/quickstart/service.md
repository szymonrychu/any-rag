# Quickstart: service and container

The release image `ghcr.io/szymonrychu/any-rag` (multi-arch, non-root, MiniLM baked in) runs `any-rag serve` on port 8080. The `docker-compose.yml` used below is not in the repository yet, so the compose steps cannot be run as written until it is added; the `docker run` command needs only the image (CI only checks the local and stdio quickstarts).

With compose (SQLite on a volume by default, `docker compose --profile postgres up` adds a pgvector Postgres):

```sh
docker compose up -d
curl -s http://127.0.0.1:8080/readyz
```

With plain Docker, using the [MCP over HTTP example config](../../examples/mcp-http/any-rag.yaml):

```sh
docker run --rm -p 127.0.0.1:8080:8080 \
  -v "$PWD/examples/mcp-http/any-rag.yaml:/etc/any-rag.yaml:ro" \
  ghcr.io/szymonrychu/any-rag:latest \
  serve --config /etc/any-rag.yaml --listen 0.0.0.0:8080 --insecure
```

`--insecure` is acceptable here only because the port is published on loopback. For anything shared, set `auth.oidc.issuer` and `server.public_url` instead and put TLS in front. Then use the [remote client](remote-client.md) against it.
