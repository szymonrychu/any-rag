# Guide: receiving any-sdd specs

[any-sdd](https://github.com/szymonrychu/any-sdd) is a spec-driven development service. It can push every spec it manages (index, every document kind including custom kinds, one document per card, tasks and comments) into an any-rag collection, so agents and people find specs and single cards with the normal search. any-rag needs no any-sdd specific setting: the push is an ordinary authenticated multipart ingest, and everything below is plain any-rag config. Config keys: [config reference](../reference/config.md); auth and groups: [OIDC and access](oidc-and-access.md).

## What arrives

any-sdd uploads to `POST /api/v1/collections/<collection>/documents` as its service account: a static bearer token, or an OAuth client-credentials token (client id and secret) it fetches itself. Per spec `<name>` it writes these paths, each with meta keys:

| Path | `sdd_kind` | Content |
|---|---|---|
| `specs/<name>/index.md` | `index` | title with the spec id, tenant, status, progress, approval, a graph, the list of documents with links, the decisions and the spec comments |
| `specs/<name>/plan.md` | `plan` | outline of the plan: card titles with ids and links |
| `specs/<name>/research-<topic>.md` | `research` | outline of one research topic (`<topic>` is a slug of the topic: lowercase letters and digits, runs of anything else joined by `-`; `research.md` for a research document without topic) |
| `specs/<name>/impl-plan.md` | `impl_plan` | outline of the implementation plan |
| `specs/<name>/retro.md` | `retro` | outline of the retro |
| `specs/<name>/<kind>.md` | `<kind>` | outline of a custom kind (for example `adr`, `runbook`) |
| `specs/<name>/<kind-file>/card-<id>.md` | `card` | one card: its text, its ancestor titles as the heading path |
| `specs/<name>/tasks.md` | `tasks` | the list of tasks with status and links |
| `specs/<name>/tasks/T-<n>.md` | `task` | one task with its comments |

A kind file is an outline when the kind has a card tree; a kind with published versions but no card tree holds its published body instead. `<kind-file>` is the file name of the kind without `.md` (`plan`, `research-<topic>`, `impl-plan`, `retro` or the custom kind). Every card and task is its own document, so a large spec does not hit the `max_per_document` cap of search, and a hit is one card.

Every document names its ids in the text: the spec id (`S-12`), the card id (`(card 345)` in the heading), the task id (`T-7`), the tenant, and the published version of the kind when there is one. The text also carries the link to the page of the any-sdd web UI it came from (for example `.../specs/S-12/outline/plan?card=345`), because search hits carry no meta. Comments are part of the index (spec comments) or of the task document (task comments), as `### Comment <id> by <author> on <date>`.

Meta keys:

- `sdd_spec`: the spec name (the `<name>` of the path).
- `sdd_kind`: the kind from the table.
- `sdd_status`: the spec status at push time.
- `sdd_ref`: the spec id (`S-12`).
- `sdd_tenant`: the any-sdd tenant.
- `sdd_card`: the card id (card documents).
- `sdd_task`: the task id (task documents).
- `sdd_version`: the latest published version of the kind (card documents of a published kind).

Ingest merges meta: a key set on an earlier push stays unless a later push sends the same key with a new value, so a changed value overwrites and a key that is no longer sent is left as it was. Re-pushing the same content is a no-op, so the push is safe to repeat. Only files a spec actually has are sent.

## Removal

any-sdd removes documents itself, with `DELETE /api/v1/collections/<collection>/documents/<path>`. The service account therefore needs the write rule on `specs/**` (the example below has it).

- A spec in status `archived` is removed from the collection: all its documents are deleted, none is uploaded.
- On every push of a live spec, any-sdd lists the documents tagged `sdd_spec=<name>` under `specs/<name>/` and deletes those the fresh render did not produce: a deleted card, a removed research topic or custom kind, a task that is gone, a file of an older layout.
- After an upgrade of any-sdd that changes the layout, run `any-sdd rag push --all` once per tenant; it re-renders every spec regardless of the cursor and prunes the old files.

## 1. Create the collection

Declare a collection named `sdd` with an embedder (see the [embedders guide](embedders.md)); any-sdd is configured with the collection name to push to, and the examples here use `sdd`. Without a config entry an admin can create it with `any-rag collections create sdd --embedder minilm`, where `minilm` is an embedder name from your config.

## 2. Grant the service account write

Give the any-sdd service account a group in your identity provider, for example `sdd-writers`, and map it as described in the OIDC guide. Then add an access rule: the first matching rule wins, so keep it before any broader `*` rule.

```yaml
access:
  rules:
    - name: sdd
      collection: sdd
      path: "specs/**"
      write: [sdd-writers]
      read: [employees, sdd-writers]
```

The rule above lets both groups read. Callers in neither group do not see the collection's documents at all.

## 3. Tenant

any-sdd sends its own tenant name as the `X-Any-Rag-Tenant` header. Use the same tenant name in any-sdd and in any-rag `tenancy.tenants`, and grant the service account group to that tenant:

```yaml
tenancy:
  tenants:
    - name: team-a
      groups: [sdd-writers, employees]
```

With one granted tenant the header is optional; with several it is required unless `tenancy.default_tenant` is one of them (then that tenant is used), and a name not granted is 403 ([multitenancy](multitenancy.md)). Without `tenancy.tenants` the header is ignored.

## 4. Check the config

This block writes the three pieces above into a scratch config and validates it. It needs neither any-sdd nor a running service:

```sh ci
mkdir -p "$PWD/.any-sdd-guide" && cd "$PWD/.any-sdd-guide"
cat >sdd.config.yaml <<'YAML'
embedders:
  api:
    kind: openai
    base_url: https://embeddings.example.com/v1
    model: text-embedding-3-small
    dimensions: 1536
    api_key: unused
collections:
  - name: sdd
    embedder: api
access:
  rules:
    - name: sdd
      collection: sdd
      path: "specs/**"
      write: [sdd-writers]
      read: [employees, sdd-writers]
tenancy:
  tenants:
    - name: team-a
      groups: [sdd-writers, employees]
YAML
any-rag config validate --config sdd.config.yaml
```

## Searching specs

Search the collection like any other: `any-rag search "retry policy" --collection sdd`, or the MCP `search` tool. A hit is one paragraph of a card or task document; its path is `specs/<name>/<kind-file>/card-<id>.md` or `specs/<name>/tasks/T-<n>.md`, and the ids and the link to the any-sdd page are in the text. To list every file of one spec, look it up by meta:

```sh
any-rag meta find sdd_spec my-spec
```

The MCP tool `find_by_meta` takes the same arguments (`key: sdd_spec`, `value: my-spec`); the HTTP form is `GET /api/v1/meta/meta/sdd_spec/my-spec`. Results come in path order and only include documents the caller may read. Use key `sdd_kind` with value `card` to list every card, `sdd_card` or `sdd_task` with an id for one card or task, or `sdd_status` for one status. `sdd_*` keys are public meta, but search hits do not carry meta: read it with `get` (the document) or find documents with `find_by_meta`.
