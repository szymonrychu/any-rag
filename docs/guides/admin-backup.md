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

The image is distroless: it has no shell and no `tar`, so `kubectl exec` into it is not a way to run a backup and `kubectl cp` cannot read from it. Never run the export in the live `serve` pod either: its server is writing, which breaks the quiesced rule. Instead stop the server, run the command in a one-off pod from the same image, config and volume, and read the archive from a second throwaway pod that has a shell.

This applies to SQLite on the chart's PVC. With Postgres there is no data volume: run the command from any pod or host that reaches the database with the same config and write `--out` anywhere with room. The names below are the chart's with a release called `any-rag` in namespace `rag` (`<fullname>` is the release name, plus `-any-rag` unless it already contains `any-rag`): the Deployment, the ConfigMap (mounted at `/etc/any-rag`, file `any-rag.yaml`) and the PVC (mounted at `/data`) all share it. The config must carry the `local.principal` and `access.admins` keys above: set them under `config:` in the chart values and upgrade the release first. Pin the same image tag as the Deployment.

1. Stop the server. The PVC is ReadWriteOnce, so the one-off pod needs the Deployment's pod gone:

   ```sh
   kubectl -n rag scale deploy/any-rag --replicas=0
   kubectl -n rag wait --for=delete pod -l app.kubernetes.io/instance=any-rag --timeout=120s
   ```

2. Export in a one-off pod (`backup-pod.yaml`; it mirrors the chart's security context, so the PVC is writable through `fsGroup`):

   ```yaml
   apiVersion: v1
   kind: Pod
   metadata: {name: any-rag-backup, namespace: rag}
   spec:
     restartPolicy: Never
     securityContext: {runAsNonRoot: true, runAsUser: 65532, runAsGroup: 65532, fsGroup: 65532, seccompProfile: {type: RuntimeDefault}}
     containers:
       - name: any-rag
         image: ghcr.io/szymonrychu/any-rag:X.Y.Z
         args: [admin, export, --config, /etc/any-rag/any-rag.yaml, --out, /data/backup.tar.gz]
         env:
           - {name: ANY_RAG_DATABASE__DRIVER, value: sqlite}
           - {name: ANY_RAG_DATABASE__URL, value: "file:/data/any-rag.db"}
         securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}
         volumeMounts:
           - {name: config, mountPath: /etc/any-rag, readOnly: true}
           - {name: tmp, mountPath: /tmp}
           - {name: data, mountPath: /data}
     volumes:
       - {name: config, configMap: {name: any-rag}}
       - {name: tmp, emptyDir: {}}
       - {name: data, persistentVolumeClaim: {claimName: any-rag}}
   ```

   ```sh
   kubectl apply -f backup-pod.yaml
   kubectl -n rag wait --for=jsonpath='{.status.phase}'=Succeeded pod/any-rag-backup --timeout=30m
   kubectl -n rag logs any-rag-backup      # the per-table row counts
   kubectl -n rag delete pod any-rag-backup
   ```

   The spool files and the temporary archive are written under `/data` next to `--out`, so the PVC needs room for the uncompressed database on top of the live one.

3. Copy the file out through a throwaway pod that has a shell and `tar` and mounts the same PVC:

   ```sh
   kubectl -n rag run backup-reader --image=busybox:1.37 --restart=Never --overrides='{
     "spec": {"containers": [{"name": "backup-reader", "image": "busybox:1.37", "command": ["sleep", "3600"],
       "volumeMounts": [{"name": "data", "mountPath": "/data"}]}],
       "volumes": [{"name": "data", "persistentVolumeClaim": {"claimName": "any-rag"}}]}}'
   kubectl -n rag wait --for=condition=Ready pod/backup-reader
   kubectl -n rag cp backup-reader:/data/backup.tar.gz ./backup.tar.gz
   kubectl -n rag delete pod backup-reader
   ```

4. Scale back up (use the chart's `replicaCount`):

   ```sh
   kubectl -n rag scale deploy/any-rag --replicas=1
   ```

Import is the same flow: scale to 0, copy the archive onto the PVC through the `backup-reader` pod (`kubectl -n rag cp ./backup.tar.gz backup-reader:/data/backup.tar.gz`, with the pod mounting the PVC as above, then delete it), run the one-off pod with `args: [admin, import, --config, /etc/any-rag/any-rag.yaml, /data/backup.tar.gz]` (add `--replace` for a database that already holds data), delete the archive from the PVC when done, then scale back up.
