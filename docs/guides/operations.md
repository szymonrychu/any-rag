# Guide: operations

## Postgres

SQLite is the default and fits one writer. For a shared service use Postgres with the pgvector extension (`pgvector/pgvector` images work; the migration runs `CREATE EXTENSION IF NOT EXISTS vector`, so the role needs the right to create it, or an admin creates it once):

```yaml
database:
  driver: postgres
  url: postgres://anyrag@db.example.com:5432/anyrag?sslmode=require
```

Keep the password out of the file: set `ANY_RAG_DATABASE__URL` to the full URL from a secret. `config show` masks it. Migrations are embedded and run at startup; they are forward-only, so take a backup before upgrading. CI runs the migrations and the store tests against pgvector Postgres.

### Limits

`database.max_connections` (default 8) caps the Postgres pool, one connection of which the job listener holds, and `database.acquire_timeout` (default 5s) bounds the wait for a free one. `search.timeout` (default 10s) is the time for the ranked lists of a search, and again for loading its hits: methods that finish return their hits and a note names the others (`X-Any-Rag-Note`, MCP `note`), and a search where none finished fails as timed out (HTTP 503 with `Retry-After`). `search.max_per_caller` (default 3) is the number of searches one token subject has in flight; a further one waits up to `search.timeout`, then fails as busy (HTTP 429 with `Retry-After`). 0 turns a search limit off; `database.max_connections: 0` uses pgxpool's own default (the larger of 4 and the number of CPUs) and `database.acquire_timeout: 0` waits without a limit (only the caller's context bounds it).

### Migrating ahead of startup

`any-rag migrate` applies every pending migration to the configured local database (the SQLite file of the local tenant, or Postgres), prints `migrated <driver> to version N` (`-o json` gives `{driver, version}`) and exits 0. Run it as an init container or a CI step; it needs no embedder and is refused (exit 78) when `remote.url` is set. Startup migration is unchanged, so running it is optional, and running it twice is a no-op. The Helm chart runs it as an initContainer when `database.driver` is postgres (turn it off with `migrate.enabled: false`).

## Roles and workers

`server.roles` picks what a process runs: `api`, `mcp`, `ui`, `worker`. A worker polls the job queue (embedding, restamping, tombstone collection); jobs are leased (`queue.lease`), retried up to `queue.max_attempts`, then marked `dead`. To scale, run several replicas against one Postgres: web replicas with `roles: [api, mcp, ui]` and worker replicas with `roles: [worker]`, and raise `queue.workers` for embedding throughput (bounded by your embedder's rate limits). Watch `any-rag jobs list --status dead` and `GET /readyz` (store reachable) and `GET /healthz`.

## Monitoring

`serve` (never the CLI, `mcp` or `ui`) exposes three unauthenticated endpoints on the main listener:

| Endpoint | Meaning |
|----------|---------|
| `GET /healthz` | The process is up. Use it as the liveness probe. |
| `GET /readyz` | 200 when the store is reachable (the database answers a real query) and the process is not shutting down; 503 otherwise. Migrations run at startup before the listener opens, so a ready process has a migrated schema. Use it as the readiness probe. |
| `GET /metrics` | Prometheus text format. |

Like `/healthz`, `/metrics` needs no token, so keep it off public ingress paths. `server.metrics.enabled` (default true) turns it off; `server.metrics.listen` (for example `0.0.0.0:9090`) serves it on a separate address instead, and then it is not on the main listener. Labels never carry a tenant, user, collection or document.

| Metric | Type | Labels | Meaning |
|--------|------|--------|---------|
| `anyrag_http_requests_total` | counter | `route`, `method`, `code` | Requests by route pattern (for example `GET /api/v1/jobs/{id}`, never the raw path; `unmatched` for no route) and status class (`2xx`). |
| `anyrag_http_request_duration_seconds` | histogram | `route`, `method`, `code` | Request duration. |
| `anyrag_jobs` | gauge | `kind`, `state` | Jobs in the table (`queued`, `running`, `done`, `failed`, `dead`), cached for 5 seconds. Alert on `state="dead"`. |
| `anyrag_job_duration_seconds` | histogram | `kind` | Job handler duration. |
| `anyrag_job_failures_total` | counter | `kind` | Handler runs that returned an error (including ones that are retried). |
| `anyrag_embedder_request_duration_seconds` | histogram | `embedder` | Embedder requests, documents and queries, by config name. |
| `anyrag_embedder_errors_total` | counter | `embedder` | Failed embedder requests. |
| `anyrag_search_duration_seconds` | histogram | `methods` | Search duration by method set, such as `lexical+vector`. |
| `anyrag_build_info` | gauge | `version`, `commit` | Always 1. |

The standard Go (`go_*`) and process (`process_*`) metrics are included. The Helm chart can add the `prometheus.io/*` pod annotations (`metrics.scrapeAnnotations`) and a prometheus-operator ServiceMonitor (`metrics.serviceMonitor.enabled`), both off by default; its probes use `/healthz` and `/readyz`.

## Backups

- Postgres: `pg_dump` or your platform's snapshots; this is the whole state.
- SQLite: copy the database file while the service is stopped, or use `sqlite3 <db> ".backup <file>"`.
- Portable: `any-rag export --out backup.tar.gz` writes documents, tombstones and embeddings of every collection the principal may read, and `any-rag import backup.tar.gz` restores them (documents go through ingest, so the target's access rules apply). See the [sync guide](sync.md).
- Full copy: `any-rag admin export` and `admin import` copy the whole database (every tenant, ids, history, jobs); see [admin backup](admin-backup.md).

Protect backups like the live data. Export bundles are plain `tar.gz` files and database dumps are unencrypted: both can hold confidential documents, and a bundle carries every collection the principal could read. Encrypt them before they leave the host (for example with `age` or `gpg`, or encrypted storage), restrict who can read them, and expire old copies.

Secrets live outside the database and should stay out of backups, or be backed up separately and encrypted:

- The config file and its secrets: `ui.session_key`, `remote.token` and the password inside the database URL. Keep them in environment variables (`ANY_RAG_UI__SESSION_KEY`, `ANY_RAG_REMOTE__TOKEN`, `ANY_RAG_DATABASE__URL`) fed from a secret store, so a copy of the config file holds no values.
- The cached login token of `any-rag login`: `tokens.json` in the `any-rag` directory of the user config dir (`$XDG_CONFIG_HOME` or the OS default), mode 0600. Exclude it from home-directory backups.

After restoring a backup, or if any of these may have leaked, rotate `ui.session_key` (this signs out every UI session; sessions live in the database table `ui_sessions`, which backups and exports leave out) and the other secrets.

## Upgrades and security

Pin the image to a version tag. Put TLS in front of `serve` and set `auth.oidc.issuer` ([OIDC guide](oidc-and-access.md)); without it only a loopback bind is allowed. Logs go to stderr (`log.format: json` for collectors) and never carry tokens.
