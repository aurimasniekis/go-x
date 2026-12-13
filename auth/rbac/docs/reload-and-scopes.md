---
title: Reloading and token scopes
weight: 20
summary: Atomic reloads after grants change, and Covers and Cap for narrowing token scopes.
---

## Reload

`Reload(ctx)` calls the loader, builds a fresh enforcer and swaps it in atomically. Concurrent `Allowed`
calls see the old grants or the new ones, never a half-loaded set. If the loader fails, the error wraps
`ErrLoad` and the previous grants stay in force; a Casbin failure wraps `ErrBuild`. Call it after the transaction that changed grants commits.

## Token scopes

`Permissions(subject, domain)` returns what a subject holds in a domain. To issue a token:

```go
owner := e.Permissions(user, domain)
scope := rbac.Cap(owner, requested) // what the owner may actually delegate
ok := rbac.Covers(owner, scope)     // always true; use Covers to validate a scope you did not compute
```

`Cap` returns nil when nothing is delegable. Store the result as `Grant{..., Role: role, Narrowed: true,
Permissions: scope}`: an empty scope then grants nothing. Never store it without `Narrowed`, which means
the whole role.

Wildcards in `have` cover anything; a wildcard in the wanted set needs a wildcard in `have`.
