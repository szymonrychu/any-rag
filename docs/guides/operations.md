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

`server.roles` picks what a process runs: `api`, `mcp`, `ui`, `worker`. A worker polls the job queue (embedding, restamping, tombstone collection); jobs are leased (`queue.lease`), retried up to `queue.max_attempts`, then marked `dead`. To scale, run several replicas against one Postgres: web replicas with `roles: [api, mcp, ui]` and worker replicas with `roles: [worker]`, and raise `queue.workers` for embedding throughput (bounded by your embedder's rate limits). Watch `any-rag jobs list --status dead` and `GET /readyz` (store reachable) and `GET /healthz`.

## Backups

- Postgres: `pg_dump` or your platform's snapshots; this is the whole state.
- SQLite: copy the database file while the service is stopped, or use `sqlite3 <db> ".backup <file>"`.
- Portable: `any-rag export --out backup.tar.gz` writes documents, tombstones and embeddings of every collection the principal may read, and `any-rag import backup.tar.gz` restores them (documents go through ingest, so the target's access rules apply). See the [sync guide](sync.md).

Protect backups like the live data. Export bundles are plain `tar.gz` files and database dumps are unencrypted: both can hold confidential documents, and a bundle carries every collection the principal could read. Encrypt them before they leave the host (for example with `age` or `gpg`, or encrypted storage), restrict who can read them, and expire old copies.

Secrets live outside the database and should stay out of backups, or be backed up separately and encrypted:

- The config file and its secrets: `ui.session_key`, `remote.token` and the password inside the database URL. Keep them in environment variables (`ANY_RAG_UI__SESSION_KEY`, `ANY_RAG_REMOTE__TOKEN`, `ANY_RAG_DATABASE__URL`) fed from a secret store, so a copy of the config file holds no values.
- The cached login token of `any-rag login`: `tokens.json` in the `any-rag` directory of the user config dir (`$XDG_CONFIG_HOME` or the OS default), mode 0600. Exclude it from home-directory backups.

After restoring a backup, or if any of these may have leaked, rotate `ui.session_key` (this signs out every UI session) and the other secrets.

## Upgrades and security

Pin the image to a version tag. Put TLS in front of `serve` and set `auth.oidc.issuer` ([OIDC guide](oidc-and-access.md)); without it only a loopback bind is allowed. Logs go to stderr (`log.format: json` for collectors) and never carry tokens.
