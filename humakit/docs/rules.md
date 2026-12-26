---
title: Operation rules
weight: 40
summary: Refuse operations that have no rule, and give schemas package-prefixed names.
---


To keep each rule next to its operation, use the
[operation registry](operations.md). For rules kept in a table,
`RequireRules` fails closed: every operation must have a rule, keyed by its
operation ID.

```go
rules := map[string]Rule{"get-me": {Session: true}, "list-users": {Perm: "user:read"}}
humakit.RequireRules(api, rules, func(ctx huma.Context, r Rule) error {
    return authorize(ctx.Context(), r)
})
```

- An operation with no rule is answered with a 403 problem and never reaches
  its handler.
- When `check` returns an error, the request is answered with
  `humakit.Problem(err)`: return apperr errors such as `ErrUnauthenticated`,
  `ErrMFARequired` or `ErrForbidden`.
- `check` may be nil to only require that a rule exists.
- `rules` is read on every request; do not modify it after registering.

To catch a forgotten rule before serving, call `humakit.MissingRules(api, rules)`
after registering all operations and fail start-up (or a test) if it is not
empty.

## Schema names

`humakit.SchemaNamer` prefixes OpenAPI schema names with the capitalized
package name (`audit.Record` becomes `AuditRecord`), so equal type names from
different packages never collide:

```go
cfg.Components.Schemas = huma.NewMapRegistry("#/components/schemas/", humakit.SchemaNamer)
```

`NewSchemaNamer("example.com/app/api")` leaves the types of the listed
packages unprefixed.
