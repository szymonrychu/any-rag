# Admin backup

`any-rag admin export` writes a full, end-to-end copy of a local database to a `.tar.gz`, and `admin import` restores it. Only an admin can run them, and only against a local database (no HTTP endpoint, no remote). The archive holds every row of every tenant: collections, documents, ids, history, tombstones, embeddings, jobs and sync cursors. It is portable between SQLite and Postgres. For a per-collection copy that goes through ingest, use [`export` and `import`](sync.md) instead.

## Make the local principal an admin

Local commands run as `local.principal`. The default principal (group `*`) is not an admin. Give the principal a group and list that group in `access.admins`:

```yaml
local:
  principal:
    subject: operator
    groups: [admins]
access:
  admins: [admins]
```

Without it both commands fail with "the local principal is not an admin".

## Export and import

```sh ci
mkdir -p backup && cd backup
any-rag models pull
cat >src.yaml <<'YAML'
database: {driver: sqlite, url: "file:./src.db"}
embedders:
  minilm: {kind: local, model: sentence-transformers/all-MiniLM-L6-v2}
collections:
  - {name: notes, embedder: minilm}
local: {principal: {subject: operator, groups: [admins]}}
access:
  admins: [admins]
  rules:
    - {collection: "*", path: "**", read: [admins], write: [admins]}
YAML
sed 's/src\.db/dst.db/' src.yaml >dst.yaml
printf '# Plan\n\nShip the backup guide.\n' >plan.md
any-rag --config src.yaml ingest plan.md --collection notes
any-rag --config src.yaml admin export --out backup.tar.gz
any-rag --config dst.yaml admin import backup.tar.gz
any-rag --config dst.yaml get notes/plan.md
if any-rag --config dst.yaml admin import backup.tar.gz; then echo "expected a refusal" >&2; exit 1; fi
any-rag --config dst.yaml admin import backup.tar.gz --replace
```

Both commands print the row count of each table (`-o json` for machine output). The export is written to a temporary file next to `--out` and renamed when it succeeds, so a failed export never replaces an existing archive.

## Rules

- **Empty target.** Import refuses a database that holds any collection or document (exit 1, with a hint). `--replace` wipes every tenant's data, then restores. A fresh database is empty only for these commands: they do not create the configured collections.
- **Quiesced server.** Stop `serve` (and any other writer) before exporting or importing. Export reads table by table, so a running writer gives an inconsistent copy; import with a writer running fails the writer.
- **Same schema version.** Import accepts only an archive of the schema version of the running binary. A newer archive needs a newer binary. For an older archive, restore it with the binary that wrote it, let that binary migrate, then export again.
- **Same instance.** The restored database keeps the source's instance id (and so its sync identity). Use a restore to move or recover an instance, not to run two copies side by side.
- **Spool space.** Export spools table data next to `--out` before writing the archive, so that directory needs room for the uncompressed database. Put `--out` on a volume with space.

## Kubernetes

Scale the release to zero writers (SQLite on a PVC already runs a single replica, Recreate), then run the command in a pod that mounts the data volume and the config, for example a one-off pod from the same image, or the pod itself with the server stopped. With `kubectl exec`:

    kubectl exec -n rag deploy/any-rag -- any-rag admin export --out /data/backup.tar.gz
    kubectl cp rag/<pod>:/data/backup.tar.gz ./backup.tar.gz

The pod's config needs the `local.principal` and `access.admins` keys above, and `/data` (not the read-only root filesystem) must hold the archive. For Postgres, run the command from any pod or host that reaches the database with the same config.
