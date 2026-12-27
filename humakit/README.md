# humakit

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/humakit.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/humakit)

Helpers for [huma](https://github.com/danielgtaylor/huma) v2 APIs: apperr
problems as huma errors, If-Match and ETag, opaque cursor pagination,
Idempotency-Key replay over a store interface, package-prefixed schema names,
an operation registry with a rule per operation and a middleware that refuses
operations that have no rule.

## Install

```sh
go get github.com/aurimasniekis/go-x/humakit@latest
```

## Usage

```go
humakit.Install() // once, at start-up: huma's own errors become problems

cfg := huma.DefaultConfig("My API", "1.0.0")
cfg.Components.Schemas = huma.NewMapRegistry("#/components/schemas/", humakit.SchemaNamer)
api := humago.New(mux, cfg)

humakit.RequireRules(api, rules, func(ctx huma.Context, r Rule) error {
    return authorize(ctx.Context(), r) // returns apperr errors
})

huma.Register(api, op, func(ctx context.Context, in *UpdateInput) (*Output, error) {
    cur, err := store.Get(ctx, in.ID)
    if err != nil {
        return nil, humakit.Problem(err)
    }
    if err := humakit.IfMatch(in.IfMatch, humakit.ETag(cur)); err != nil {
        return nil, humakit.Problem(err) // 428 or 412
    }
    // ...
})
```

`ETag` has a stable, documented format, and `ETagField` with `TagItems` gives
list items an `etag` field that clients echo as `If-Match`.

`IfMatch` also accepts the current tag as a compressing proxy may return it:
weak (`W/"..."`), and for tags made by `ETag` with a `-gzip`, `-br`, `-zstd` or
`-deflate` suffix. This departs from the strong comparison of RFC 9110, also for
tags of your own (`W/` is ignored); see
[Preconditions and pagination](docs/preconditions-and-pagination.md). Hash only
what a user can edit, or background writes cause 412 too.

A handler returns `humakit.Problem(err)`: an [apperr](../apperr) error keeps
its code, message and fields, any other error becomes an opaque 500.
`reauth_required` and `mfa_required` are 401, a stale If-Match is 412.

Add extension members, such as a request ID, to a problem and declare them
in the OpenAPI schema:

```go
// once, at start-up
type problemExtensions struct {
    RequestID string `json:"request_id" doc:"Identifier to quote in a report"`
}
if err := humakit.DocumentExtensions[problemExtensions](api); err != nil {
    return err
}

// in a handler
p := humakit.Problem(err)
if err := p.SetExtension("request_id", requestID); err != nil {
    log.Error("extension member", "error", err)
}
return nil, p
```

## Operation registry

Register each operation with who may call it:

```go
ops, err := humakit.NewOperations(api, authorize) // func(ctx, permission string) error
if err != nil {
    return err
}
humakit.Add(ops, op, humakit.Can(itemRead).MCP("read", ""), getItem) // or SignedIn(), Public()
if err := ops.Check(); err != nil {                                  // nothing bypassed Add
    return err
}
```

The rule is enforced before the input is read and published as `x-mcp-*`
extensions, so permission names are public with the OpenAPI document.

## Guides

- [Errors](docs/errors.md): problems, codes and the Install caveat.
- [Operation registry](docs/operations.md): rules, MCP extensions and Check.
- [Preconditions and pagination](docs/preconditions-and-pagination.md):
  If-Match, ETags and opaque cursors.
- [Idempotency](docs/idempotency.md): Idempotency-Key replay and stores.
- [Operation rules](docs/rules.md): refusing operations without a rule and
  naming schemas.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
