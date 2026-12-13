---
title: Domains and grants
weight: 10
summary: How global and per-domain grants combine, and how to narrow a role or grant permissions directly.
---

## Domains

A request is (subject, domain, object, action). A grant belongs to one domain:

| Grant domain | Applies in |
| ------------ | ---------- |
| `team-a` | `team-a` only |
| `*` ([`rbac.Global`](../rbac.go)) | every domain, and `*` itself |

The permissions a subject has in a domain are the union of its grants in that domain and in `*`. Asking
about domain `*` matches grants in `*` only. `Domains` lists every domain with a grant (`*` first) and
`RolesIn` the roles effective in a domain.

## Whole role, narrowed role, direct permissions

- `Grant{Subject, Role, Domain}`: the whole role.
- `Grant{Subject, Role, Domain, Narrowed: true, Permissions}`: only the listed permissions of the role, for
  example an API token limited to reading. Permissions the role lacks make the grant invalid. `Narrowed` is
  explicit: with it, an empty `Permissions` grants nothing; without it, `Permissions` next to a `Role` is
  a load error (ignored and logged), so a nil or empty slice never widens to the whole role.
- `Grant{Subject, Domain, Permissions}`: exactly those permissions, no role.

Narrowed and direct grants are not roles: `RolesIn` and `HoldsRole` skip them. Invalid grants (unknown
role, empty subject or domain, nothing to grant) are ignored and logged with `WithLogger`: bad data never
widens access.

## Several subjects

`AllowedAll(subjects, domain, perm)` is true only if every subject is allowed, and false for an empty or nil
slice. Pass a token and the user who created it so the token never exceeds its creator.
