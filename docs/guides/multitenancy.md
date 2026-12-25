# Multitenancy

A tenant is a hard isolation boundary: every row and query is tenant-scoped (row-level, one database), so one tenant never sees another's collections, documents, links, jobs or sync feed. Tenants are declared in config only.

## Service: tenants from token groups

```yaml
tenancy:
  tenants:
    - name: team-a
      groups: [team-a-users]
      access:
        admins: [team-a-admins]
        rules:
          - collection: "*"
            path: "**"
            read: [team-a-users]
            write: [team-a-admins]
    - name: team-b
      groups: [team-b-users, shared-staff]
    - name: partner
      groups: [shared-staff]
```

- The caller's groups (after `auth.groups_prefix` and `auth.groups_map`) are matched against each tenant's `groups`. `*` is never allowed there.
- One granted tenant is used as is. Several granted tenants need the `X-Any-Rag-Tenant: <name>` request header (`/api`, `/mcp`, web UI) naming one of them; without it, `tenancy.default_tenant` is used when it is one of the granted tenants (so clients that cannot send the header, such as MCP connectors, still work). The default never grants a tenant the groups do not.
- No grant, several granted with no selection and the default not among them, or a header naming a tenant that is not granted is 403. A header naming an ungranted tenant is 403 even when exactly one tenant is granted. Without `tenancy.tenants` the header is ignored.
- A client that cannot send `X-Any-Rag-Tenant` (a claude.ai connector) uses `https://rag.example.com/t/<tenant>/mcp`: it works as `/mcp` with that header (same grant check, 403 when the tenant is not granted or a header names another one), with its own metadata at `/.well-known/oauth-protected-resource/t/<tenant>/mcp`.
- `tenancy.tenants` is mutually exclusive with `auth.claims.tenant` and `tenancy.require_claim`: there is one tenant source.

## Per-tenant access

A tenant with its own `access` block (admins and rules, same syntax as the global [access](oidc-and-access.md)) uses it for reads, writes, stamping and the ACL restamp. A tenant with an empty block uses the global `access`. Changing one tenant's rules restamps only that tenant.

## Web UI

A user granted several tenants gets a tenant picker in the page layout, and a choose-a-tenant page (one button per tenant) on a page load before any choice. The choice (`POST /auth/tenant`, CSRF-checked) is kept in a sealed `anyrag_tenant` cookie bound to the user, and selects the tenant of every UI request. An explicit `X-Any-Rag-Tenant` header wins over the cookie. A choice the user is no longer granted is 403. A new login of the same person keeps it; another person's login ignores it. Users with one tenant see no picker.

## Local and remote client

Locally the tenant is set by `--tenant` or `ANY_RAG_TENANT` (the variable wins, so an environment pins the tenant whatever flags a wrapper passes). With the sqlite driver the store becomes `<data_dir>/tenants/<tenant>.db` (mode 0700), so tenants never share a file; with postgres tenants share the database and are separated by rows. An invalid name is a config error (exit 78). The local tenant is not checked against `tenancy.tenants`: that list maps token groups for the authenticated service. `any-rag whoami` prints the tenant and database file. In remote client mode the tenant is sent as `X-Any-Rag-Tenant` on every request.

Per project, in its `mise.toml`:

```toml
[env]
ANY_RAG_TENANT = "project-a"
```

`any-rag serve` with a local tenant uses it as the default tenant.
