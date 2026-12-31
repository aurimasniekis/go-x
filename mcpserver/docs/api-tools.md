---
title: Offer an API as MCP tools
weight: 10
summary: "Choose the operations agents may call, from OpenAPI extensions, a classifier or a hand-written registry, and how arguments become requests."
---

Every tool is one operation of your HTTP API. The tool describes the
operation to the model (name, description, class, input schema) and says
how its arguments become a request (method, path, parameters, body).

## From an OpenAPI document

`FromOpenAPI` reads an OpenAPI 3.x JSON document as bytes. With huma,
chi-openapi or any other generator, marshal the document to JSON first.
Mark each operation agents may call:

| Extension | Value | Meaning |
| --------- | ----- | ------- |
| `x-mcp-class` | `read`, `write`, `destructive`, `sensitive_read` or `excluded` | Required: the operation becomes a tool (`excluded`: [never offered](#excluded-operations)) |
| `x-mcp-tool` | a tool name | Optional: the default is the operationId in snake_case (`listItems` becomes `list_items`) |
| `x-mcp-permission` | a permission name | Optional: named in the description and `_meta` |

```go
tools, err := mcpserver.FromOpenAPI(doc)
```

A document that already names each operation's permission in another
extension needs no second one:
`mcpserver.WithPermissionExtension("x-required-permission")` reads that one
instead of `x-mcp-permission`. The name must start with `x-`.

The input schema is an object with one property per path and query
parameter, the header parameters you map, and `body` for a JSON request
body (`application/json` or any `+json` type, such as
`application/merge-patch+json`, which also becomes the request's
Content-Type). Parameter descriptions are kept, `$ref`s to
`#/components/schemas` are copied into the schema's `$defs`, and
unknown arguments are refused. OpenAPI 3.0 `nullable` and boolean
`exclusiveMinimum`/`exclusiveMaximum` are rewritten to JSON Schema
2020-12.

Header parameters are left out unless mapped. The default maps
`If-Match` to `if_match` and `Idempotency-Key` to `idempotency_key`;
change it with `WithHeaderArgs`:

```go
tools, err := mcpserver.FromOpenAPI(doc, mcpserver.WithHeaderArgs(map[string]string{
    "If-Match":        "if_match",
    "Idempotency-Key": "idempotency_key",
    "X-Dry-Run":       "dry_run",
}))
```

### A default If-Match

An API with optimistic concurrency often refuses a change without
`If-Match` (428). `WithDefaultIfMatch`, an option of `New`, sends a value
for write and destructive tools that have an `If-Match` header parameter
when a call leaves the argument out:

```go
srv, err := mcpserver.New(impl, tools, dispatcher, mcpserver.WithDefaultIfMatch("*"))
```

The argument becomes optional in those tools' schemas, with the value as its
`default`; a value the model gives is sent unchanged. `*` means "whatever
the current version is", so calls that omit the argument can overwrite a
concurrent change. Leave the option out where that matters.

By default the `body` argument is required exactly when the document's
requestBody is. `WithOptionalBodies()` makes it optional when its schema
requires no property, so a call that takes every default may leave it out.

### Flatten request bodies

When an operation's whole input is its JSON body, a model does better with
`{"location":"home"}` than with `{"body":{"location":"home"}}`.
`WithFlatBodies()` offers the properties of an object body as top-level
arguments:

```go
tools, err := mcpserver.FromOpenAPI(doc, mcpserver.WithFlatBodies())
```

The input schema keeps each property's description, `$defs` and
`additionalProperties: false`, and requires the properties the body requires
(when the document's requestBody is required). A call sends every argument
that is not a path, query or header parameter as the JSON request body, with
the values exactly as the client sent them: a string with a newline arrives
unchanged. The call is validated against the flattened schema, and it works
the same with `InProcess` and `Remote`. The request always has a body,
`{}` when no body argument is given.

Flattening is decided per operation, and is never an error. An operation
keeps the `body` argument when:

- the body is not a plain object: an array, a scalar, a `oneOf`, `anyOf`,
  `allOf` or `not`, a nullable object, or an object without properties;
- the body allows other properties (`additionalProperties` is true or a
  schema), which top-level arguments could not express;
- a body property has the name of a path, query or header argument.

`Tool.FlatBody` tells which tools were flattened. In a hand-written
registry set `Body` and `FlatBody` yourself and describe the properties in
`InputSchema`; without a schema, any argument is a body property.

### Excluded operations

`x-mcp-class: excluded` records that an operation must never be offered, for
example an upload that takes a multipart or binary body and so could not be a
tool at all. `FromOpenAPI` returns it, so you can list what is excluded, and
`New` leaves it out. Its parameters and request body are not read: they never
make the document fail. The returned tool has no `InputSchema` and no body, and
its `Params` are only the placeholders of its path. It still needs a unique
name (`x-mcp-tool` or an operationId), as every tool does.

The same holds when a classifier sets `ClassExcluded`. To offer such an
operation after all, change its class in the classifier, not on the returned
tool, which describes no arguments beyond the path. If the classifier gives an
excluded operation an `InputSchema`, the tool stays as the classifier made it.

## A classifier

When the classification lives in code, a reviewed table say, give
`WithClassifier`. It sees every operation with the tool drafted from it
and decides; it may set or change any field:

```go
reviewed := map[string]mcpserver.Class{
    "listItems":  mcpserver.ClassRead,
    "createItem": mcpserver.ClassWrite,
    "purgeItems": mcpserver.ClassDestructive,
}
tools, err := mcpserver.FromOpenAPI(doc, mcpserver.WithClassifier(
    func(op mcpserver.Operation, t *mcpserver.Tool) bool {
        c, ok := reviewed[op.ID]
        if !ok {
            return false // not offered to agents
        }
        t.Class = c
        t.Permission = permissionOf(op)
        return true
    }))
```

## A hand-written registry

Without OpenAPI, list the tools yourself. Without an `InputSchema`, `New`
derives one: every parameter a string, path parameters required, and
`body` an object.

```go
tools := []mcpserver.Tool{{
    Name:        "archive_item",
    Title:       "Archive an item",
    Description: "Move an item to the archive. It can be restored.",
    Class:       mcpserver.ClassWrite,
    Method:      http.MethodPost,
    Path:        "/items/{id}/archive",
    Params: []mcpserver.Param{
        {Name: "id", In: mcpserver.InPath},
        {Name: "if_match", In: mcpserver.InHeader, Header: "If-Match"},
    },
    Permission: "items:write",
}}
```

Give a real schema whenever the API accepts more than strings: the model
reads it, and arguments are validated against it before any request.

## How arguments become a request

| Argument | Request |
| -------- | ------- |
| path parameter | the `{name}` placeholder, path-escaped (`a/b` becomes `a%2Fb`); empty, `.` and `..` are refused |
| query parameter | `?name=value`; an array repeats the parameter |
| header parameter | the mapped header; control characters are refused |
| `body` | the request body, byte for byte as the client sent it; absent means no body |

Numbers keep the digits the client sent, so large IDs do not lose
precision. Objects in a query or header are sent as compact JSON. Every
request also carries `Accept: application/json` and the caller's
credentials.

## Classes

| Class | Annotations | Description tag |
| ----- | ----------- | --------------- |
| `ClassRead` | readOnlyHint, idempotentHint | `[read-only]` |
| `ClassWrite` | idempotentHint for PUT and DELETE | `[changes data]` |
| `ClassDestructive` | destructiveHint, idempotentHint for PUT and DELETE | `[DESTRUCTIVE: removes or reverses data]` |
| `ClassSensitiveRead` | readOnlyHint, idempotentHint | `[read-only, sensitive data]` |
| `ClassExcluded` | none: the tool is dropped by `New` | none |

Custom classes, filters and approval are in
[Control who sees and calls which tool](governance.md).

Annotations are hints for the client, which may ask the user before a
destructive call; they are not a security boundary. The API's own checks
are.
