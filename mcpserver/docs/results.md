---
title: Results, errors and observation
weight: 30
summary: "What a tool call returns on success and failure, how to map your API's errors, rate-limit calls, and audit and count them."
---

## Success

With the default `ShapeBody`, a 2xx answer becomes:

| API answer | Tool result |
| ---------- | ----------- |
| a JSON object | structured content and text: the body as sent |
| other JSON or text | text only (structured content must be an object) |
| no body | text `Done (HTTP 204, no content).` |
| larger than the dispatcher's limit, read | tool error `too_large`: narrow the request |
| larger than the limit, write | text `Done (HTTP 201). The answer was too large to return; the resource is at <Location>.` |

A write that succeeded is never reported as failed because its answer was
too large.

## Errors

Every failure is a tool error (`isError: true`), never a protocol error,
so the model sees it and can correct its call:

```json
{"error": {"code": "stale", "message": "the item changed since you read it",
           "status": 412, "details": {"error": {"code": "stale", "message": "..."}}}}
```

The code and message come from the API's body: RFC 9457 problem details
(`detail`, then `title`; a `code` member if present),
`{"error":{"code","message"}}` or `{"code","message"}`. Without a code,
the status names one (`not_found`, `conflict`, `precondition_failed`,
`rate_limited`, ... or `http_<status>`). `details` is the whole API
body when it is a JSON object (a text or HTML error body has no `details`), and a `Retry-After` in seconds is added as `retry_after`.

The server's own errors:

| Code | When |
| ---- | ---- |
| `invalid_arguments` | the arguments do not match the schema, or a path argument is empty, `.` or `..` |
| `rate_limited` | the limiter refused the call; `retry_after` in seconds |
| `unavailable` | the request did not complete (API unreachable, handler panic) |
| `too_large` | a read's answer was over the limit |

For an API whose errors need their own reading, `WithErrorMapper` gets
every non-2xx answer first; return nil to fall back to the default.
`ErrorResult` builds the same envelope:

```go
mcpserver.WithErrorMapper(func(t mcpserver.Tool, r mcpserver.Response) *mcp.CallToolResult {
    if r.Status == http.StatusForbidden {
        return mcpserver.ErrorResult("forbidden",
            t.Name+" needs the "+t.Permission+" permission; ask for a token that holds it", nil)
    }
    return nil
})
```

## The envelope shape

`WithResultShape(mcpserver.ShapeEnvelope)` returns every answer, success
or not, as one object, with `isError` set for a non-2xx status:

```json
{"status": 200, "etag": "\"3\"", "location": "/items/7", "request_id": "r-1",
 "body": {"id": "7"}, "truncated": false}
```

`etag`, `location` and `request_id` (from `X-Request-Id`) appear when
the API sends them. Use it when agents need the ETag for a later
`if_match`.

## Rate limits

`WithLimiter` takes anything with `Allow(key string) (bool,
time.Duration)`, such as the go-x ratelimit module. The default key is a
hash of the caller's `Authorization` header, so each token has its own
budget; give a key function to limit per user or per grant instead:

```go
mcpserver.WithLimiter(limiter, func(ctx context.Context, _ *mcp.CallToolRequest) string {
    return userIDFrom(ctx)
})
```

The HTTP handler refuses JSON-RPC batches, so a request carries one call.

## Audit and metrics

`WithObserver` is called after every tool call with a `CallInfo`: tool,
class, outcome, HTTP status and duration. It never holds arguments,
results or credentials, so it is safe to log:

```go
mcpserver.WithObserver(func(ctx context.Context, c mcpserver.CallInfo) {
    calls.WithLabelValues(c.Tool, string(c.Outcome)).Inc()
    if c.Class != mcpserver.ClassRead {
        audit.Record(ctx, "mcp.tool_called", c.Tool, string(c.Outcome))
    }
})
```

| Outcome | Meaning |
| ------- | ------- |
| `ok` | the API answered 2xx |
| `invalid` | the arguments were refused; the API was not called |
| `rate_limited` | the limiter refused the call |
| `denied` | the API answered 401 or 403 |
| `error` | the API answered another error status |
| `unavailable` | the request did not complete; `Err` holds why |

## Keep the tool reference in sync

Commit `srv.Markdown()` in your docs and compare it in a test:

```go
func TestToolReference(t *testing.T) {
    want, err := os.ReadFile("../docs/mcp-tools.md")
    if err != nil {
        t.Fatal(err)
    }
    if got := newMCPServer(t).Markdown(); got != string(want) {
        t.Error("docs/mcp-tools.md is stale; regenerate it")
    }
}
```
