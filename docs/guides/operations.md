# Guide: operations

## Postgres

SQLite is the default and fits one writer. For a shared service use Postgres with the pgvector extension (`pgvector/pgvector` images work; the migration runs `CREATE EXTENSION IF NOT EXISTS vector`, so the role needs the right to create it, or an admin creates it once):

```yaml
database:
  driver: postgres
  url: postgres://anyrag@db.example.com:5432/anyrag?sslmode=require
```

Keep the password out of the file: set `ANY_RAG_DATABASE__URL` to the full URL from a secret. `config show` masks it. Migrations are embedded and run at startup; they are forward-only, so take a backup before upgrading. CI runs the migrations and the store tests against pgvector Postgres.

## Roles and workers

`server.roles` picks what a process runs: `api`, `mcp`, `ui`, `worker`. A worker polls the job queue (embedding, restamping, tombstone collection); jobs are leased (`queue.lease`), retried up to `queue.max_attempts`, then marked `dead`. To scale, run several replicas against one Postgres: web replicas with `roles: [api, mcp, ui]` and worker replicas with `roles: [worker]`, and raise `queue.workers` for embedding throughput (bounded by your embedder's rate limits). Use Postgres for more than one process. Watch `any-rag jobs list --status dead` and `GET /readyz` (store reachable) and `GET /healthz`.

## Backups

- Postgres: `pg_dump` or your platform's snapshots; this is the whole state.
- SQLite: copy the database file while the service is stopped, or use `sqlite3 <db> ".backup <file>"`.
- Portable: `any-rag export --out backup.tar.gz` writes documents, tombstones and embeddings of every collection the principal may read, and `any-rag import backup.tar.gz` restores them (documents go through ingest, so the target's access rules apply). See the [sync guide](sync.md).

## Upgrades and security

Pin the image to a version tag. Put TLS in front of `serve` and set `auth.oidc.issuer` ([OIDC guide](oidc-and-access.md)); without it only a loopback bind is allowed. Logs go to stderr (`log.format: json` for collectors) and never carry tokens.
