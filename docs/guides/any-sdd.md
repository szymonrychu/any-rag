# Guide: receiving any-sdd specs

[any-sdd](https://github.com/szymonrychu/any-sdd) is a spec-driven development service. It can push every spec it manages (index, plan, research, implementation plan, retro and tasks) into an any-rag collection, so agents and people find specs with the normal search. any-rag needs no any-sdd specific setting: the push is an ordinary authenticated multipart ingest, and everything below is plain any-rag config. Config keys: [config reference](../reference/config.md); auth and groups: [OIDC and access](oidc-and-access.md).

## What arrives

any-sdd uploads to `POST /api/v1/collections/<collection>/documents` with a bearer token of its service account. Per spec `<name>` it writes these paths, each with three meta keys:

| Path | `sdd_kind` |
|---|---|
| `specs/<name>/index.md` | `index` |
| `specs/<name>/plan.md` | `plan` |
| `specs/<name>/research.md` | `research` |
| `specs/<name>/impl-plan.md` | `impl-plan` |
| `specs/<name>/retro.md` | `retro` |
| `specs/<name>/tasks.md` | `tasks` |

- `sdd_spec`: the spec name (the `<name>` of the path).
- `sdd_kind`: the file kind from the table.
- `sdd_status`: the spec status at push time. A later push overwrites it.

Re-pushing the same content is a no-op, so the push is safe to repeat. Only files a spec actually has are sent.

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

Search the collection like any other: `any-rag search "retry policy" --collection sdd`, or the MCP `search` tool. To list every file of one spec, look it up by meta:

```sh
any-rag meta find sdd_spec my-spec
```

The MCP tool `find_by_meta` takes the same arguments (`key: sdd_spec`, `value: my-spec`); the HTTP form is `GET /api/v1/meta/meta/sdd_spec/my-spec`. Results come in path order and only include documents the caller may read. Use key `sdd_kind` with value `plan` to list every plan, or `sdd_status` for one status. `sdd_*` keys are public meta, so they are visible in search results and `get`.
