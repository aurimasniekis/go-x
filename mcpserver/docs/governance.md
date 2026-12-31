---
title: Control who sees and calls which tool
weight: 40
summary: Open tool classes, excluded and sensitive tools, per-principal filters and presets, an approval hook for dangerous tools, a protocol version floor and the result size cap.
---

The API still decides what a token may do. These features decide what the
model is *offered* and what needs a person first.

## Classes

`Class` is a string. The predefined classes are `ClassRead`,
`ClassWrite`, `ClassDestructive`, `ClassSensitiveRead` and
`ClassExcluded`. Add your own with `WithClassTraits`:

```go
srv, err := mcpserver.New(impl, tools, d,
    mcpserver.WithClassTraits("audited", mcpserver.ClassTraits{Tag: "[audited read]", ReadOnly: true}))
```

A tool of a class the server does not know makes `New` fail with
`ErrInvalidTool`; declaring a predefined or malformed class fails with
`ErrInvalidOption`. In an OpenAPI document `x-mcp-class` takes the
predefined classes; set a custom class from a `Classifier`.

- `ClassSensitiveRead` is read-only for the annotations and tagged
  `[read-only, sensitive data]`. Keep it out of most callers' lists with a
  filter (below).
- `ClassExcluded` is a deny-list entry: `New` checks the tool and drops it.
  It is not listed, not callable, and absent from `Tools` and `Markdown`.
  `FromOpenAPI` does not read the parameters or request body of an excluded
  operation (see [Offer an API as MCP tools](api-tools.md)).

## Per-principal filters and presets

`WithToolFilter(func(ctx, Tool) bool)` applies to `tools/list` (rejected
tools are left out) and `tools/call` (a rejected tool is an "unknown tool"
protocol error, as if it did not exist). The context is the request's, so put
the principal there with HTTP middleware in front of `Server.Handler`:

```go
filter := func(ctx context.Context, t mcpserver.Tool) bool {
    p, _ := principal.From(ctx)
    return p.Preset.Allows(t)
}
```

Build presets from the helpers: `AllowClasses(ClassRead)` is a read preset,
`AnyOf(AllowClasses(ClassRead, ClassWrite), AllowNames("get_secret"))` is a
preset plus tools named one by one. `Server.ToolsFor(ctx)` returns what a
caller is offered, for docs and tests. A filter narrows the list; it is not
authorization, which stays the API's.

A filter that panics is recovered and logged (with `WithLogger`), and hides
the tool: it fails closed. With a filter set the server lists tools in one
page, so a pagination cursor never names a tool the caller cannot see. A call
the filter rejects never reaches the `CallInfo` observer, so audit rejected
calls in the filter itself if you need them.

## Filter by permission

When the tools carry a `Permission` (from `x-mcp-permission`, or set by
hand) and your application can check one, `WithPermissionFilter` is the
whole filter:

```go
mcpserver.WithPermissionFilter(func(ctx context.Context, permission string) bool {
    p, _ := principal.From(ctx)
    return p.Can(permission)
})
```

It works like `WithToolFilter`, on `tools/list`, `tools/call` and
`ToolsFor`, and a panic hides the tool. With both options a tool must pass
both, in whichever order they are given.

A tool without a permission is checked with `""`, as go-x humakit's
`Authorizer` is. A role-based check knows no `""` permission, so such tools
are hidden unless the function returns true for it.

## Approval for dangerous tools

Set `Tool.ApprovalRequired` and give the server a `WithApprover`. After the
arguments are validated and before the API is called, the approver returns an
`Approval`:

| Verdict | Result for the model | `CallInfo.Outcome` |
| ------- | -------------------- | ------------------ |
| `ApprovalAllow` (zero) | the call runs | by the API's answer |
| `ApprovalRefuse` | tool error `approval_refused` | `refused` |
| `ApprovalHold` | tool error `approval_required`, with your message and details (a request id, a URL) | `held` |

The zero `Approval` allows the call, so when the approver cannot decide (a
failed lookup, a canceled context) it must return `ApprovalRefuse` or
`ApprovalHold`, never the zero value. An approver that panics is recovered,
logged and refuses the call.

A tool that needs approval on a server with no approver is refused
(`approval_required`): it fails closed. Tools show "Needs approval before it
runs." and `_meta` `mcpserver/approval_required`. A held call is the way to
involve a person without blocking: record the request, return its id in the
details, and allow the retry once it is approved.

## Protocol version floor

`HandlerOptions.MinProtocolVersion` (for example `"2025-06-18"`) refuses a
request whose `Mcp-Protocol-Version` header is older, or not a date, with 400
and a message naming the floor. A request without the header counts as
`2025-03-26`, as the MCP specification says, so with a newer floor it is
refused too; only the initialize request, which has no header, passes. The
floor must be a `YYYY-MM-DD` date: `NewHandler` and `Server.Handler` panic
on anything else, so a typo fails at startup.

## Result size cap

A dispatcher keeps at most `DefaultMaxResponseBytes` (8 MiB) of an answer;
change it with `WithMaxResponseBytes` on `InProcess` or `Remote`. A larger
answer is never cut: a read tool fails with `too_large` (narrow the request),
a tool that changes data succeeds with a note that the answer was too large,
and a resource read fails.
