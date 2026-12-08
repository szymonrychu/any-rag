# Guide: sync

Two instances exchange documents with `push` and `pull`, and a whole collection moves offline as a bundle. Examples: [`examples/sync`](../../examples/sync/.any-rag/config.yaml) (`.any-rag/config.yaml` is the local side, found by discovery; `server.yaml` the remote, passed with `--config`).

## Model

`push` and `pull` always use the local database and name the other instance with `--remote` (default `remote.url`). The remote's credentials come from `remote.token` (`ANY_RAG_REMOTE__TOKEN`) or the cached `any-rag login`, and the remote decides tenant and groups from them: you can only push what you may write and pull what you may read. Applied documents go through the normal ingest path of the receiver: its access rules stamp the groups and it embeds them itself (embeddings are reused only when the embedding space matches). A cursor per remote, tenant and remote subject is kept in the local database and moves only past applied and skipped documents.

## Push, conflicts and pull

Push is optimistic. A document that changed on the remote since this instance last had it is a conflict (HTTP 409 inside the report): the push exits non-zero and the cursor stays before it. `--force` overwrites the remote copy; `--skip` leaves the conflicting (and forbidden) documents and moves the cursor past them, so a later `--force` no longer sees them. Pull is last writer wins: the remote's version replaces the local one.

`--dry-run` reports applied, skipped, conflicts, forbidden and reembed counts and writes nothing.

## Meta

Both the `meta` and `internal_meta` maps travel with `meta_updated_at`, in export, import, push and pull. The receiver replaces both maps when the incoming time is newer (last writer wins), also when the document content is unchanged, so a meta-only change propagates. The times come from the writing instance's clock, so keep clocks roughly in sync: a node with a skewed clock can win or lose a meta conflict wrongly.

## Links

Each document travels with every link touching it, in both directions, whose two documents the sender may read (relation and origin kept); an unlink is kept as a deleted link, so removals travel too. A link or unlink sends both of its documents again, and each link carries the time of its last change. The receiver applies the links after the documents, only for documents it applied or already had unchanged, as the applying principal (write on the source, read on the target): a live link is added, a deleted one removed, but only when the sent link changed later than the receiver's own copy, so an older copy never undoes a newer link or unlink. The receiver keeps the sender's time (to the millisecond), so a link relayed through other instances keeps its age; on equal times an unlink wins, so every instance ends with the same state. A link touching a document whose record was a conflict or forbidden is left alone, and a record only carries links of its own document. A link whose other document is not here yet is left alone; that document's own record, in a later page or a later collection of a bundle, carries the same link. Sync never touches a link it does not carry. Records are format 2; an older binary refuses the stream at the manifest.

## Deletes and 410

Deleting leaves a tombstone that travels with the feed. A background job removes tombstones older than `sync.tombstone_retention` (default 90 days, must be positive). A cursor older than the oldest kept change gets `410`: re-run with `pull --full`.

`pull --full` mirrors the remote. It re-reads the feed from the start and removes the local copies that an earlier pull from the same remote, tenant and remote subject wrote and the feed no longer returns. That includes documents the remote principal lost read access to. Local writes and other remotes' documents stay. Always run it with `--dry-run` first and read the `removed` count. It fails if a copy cannot be removed. `push --full` re-sends every document but cannot send deletes collected locally.

## Bundles

`any-rag export --out backup.tar.gz [--collection c]` writes one NDJSON file per collection with documents, tombstones, embeddings and links; `any-rag import backup.tar.gz [--collection c]` applies it (`-` reads stdin). Import is last writer wins and applies the receiver's access rules.

## Try it

This block runs in CI: a service on loopback, a local database, a conflict, then pull and a bundle into a third database.

```sh ci
cd examples/sync
any-rag config validate
any-rag config validate --config server.yaml
trap 'kill $(jobs -p)' EXIT
any-rag serve --config server.yaml >serve.log 2>&1 &
retry='--retry-connrefused --retry 30 --retry-delay 1 --retry-all-errors'
curl -sf $retry http://127.0.0.1:7979/readyz >/dev/null
remote=http://127.0.0.1:7979
mkdir -p notes edited
printf '# Plan\n\nShip the sync guide.\n' >notes/plan.md
any-rag ingest notes --collection notes
any-rag push --collection notes --remote "$remote" --dry-run
any-rag push --collection notes --remote "$remote"
printf '# Plan\n\nEdited on the server.\n' >edited/plan.md
any-rag --database-url file:./server.db ingest edited --collection notes
printf '# Plan\n\nEdited here.\n' >notes/plan.md
any-rag ingest notes --collection notes
if any-rag push --collection notes --remote "$remote"; then echo "expected a conflict" >&2; exit 1; fi
any-rag push --collection notes --remote "$remote" --force
any-rag --database-url file:./other.db pull --collection notes --remote "$remote"
any-rag --database-url file:./other.db pull --collection notes --remote "$remote" --full --dry-run
any-rag export --out notes.tar.gz --collection notes
any-rag --database-url file:./third.db import notes.tar.gz
any-rag --database-url file:./third.db get notes/plan.md
```
