---
title: Operation registry
weight: 35
summary: Register each operation with who may call it, and publish that as MCP extensions.
---

[`Add`](../operations.go) registers an operation together with its rule, so
an operation cannot be added without saying who may call it:

```go
ops, err := humakit.NewOperations(api, func(ctx context.Context, permission string) error {
    return authorize(ctx, permission) // "" means signed in only
})
if err != nil {
    return err
}

humakit.Add(ops, huma.Operation{OperationID: "health", Method: http.MethodGet, Path: "/health"},
    humakit.Public(), health)
humakit.Add(ops, huma.Operation{OperationID: "get-me", Method: http.MethodGet, Path: "/me"},
    humakit.SignedIn(), getMe)
humakit.Add(ops, huma.Operation{OperationID: "delete-item", Method: http.MethodDelete, Path: "/items/{id}"},
    humakit.Can(itemDelete).MCP("destructive", ""), deleteItem)

if err := ops.Check(); err != nil {
    return err
}
```

| Rule | The authorizer is called with |
| ---- | ----------------------------- |
| `Can(p)` | `p.String()` |
| `SignedIn()` | `""` |
| `Public()` | not called |

`Can` takes any `fmt.Stringer`, such as an `rbac.Permission`.

## Enforcement

- The rule runs as an operation middleware before the input is read: a
  refused caller gets no validation errors and the handler does not run.
- Any error from the authorizer refuses the request with
  `humakit.Problem(err)`. Return apperr errors; others become an opaque 500.
- The API's and group's middlewares run first, so put authentication there,
  with `api.UseMiddleware`, before calling `Add`. Middlewares in
  `op.Middlewares` run after the rule.
- `Add` panics at start-up on a zero `Rule` (also `Can` of a nil or empty
  permission), an unknown MCP class, and an empty or duplicate operation ID.
- Call `Add` from one goroutine before serving.

## Finding unprotected operations

`Check` returns `ErrUnregistered` naming every operation of the OpenAPI
document that was not registered with `Add`, such as a direct
`huma.Register`. Fail start-up or a test on it. It covers the whole
document, also for a registry made for a `huma.Group`.

It cannot see what is not in the document: hidden operations registered
directly and handlers added to the router. Operations that huma generates
itself, such as the `PATCH` of the `autopatch` package, are reported.

## MCP tools

The rule is written to the operation's OpenAPI extensions, which
`mcpserver.FromOpenAPI` reads:

| Extension | Value | Written for |
| --------- | ----- | ----------- |
| `x-mcp-permission` | the permission name | `Can` |
| `x-mcp-class` | the class | `Rule.MCP` |
| `x-mcp-tool` | the tool name, or the operation ID | `Rule.MCP` |

The class is `read`, `write`, `destructive`, `sensitive_read` or
`excluded`. These members replace any the operation already has.

**Permission names become public with the OpenAPI document.**

`ops.List()` returns the same facts as a slice of `OperationInfo`, sorted by
ID.
