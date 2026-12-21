---
title: The middleware stack
weight: 10
summary: "Which middleware to use, in which order and why; request IDs, error responses, access logs and metrics."
---

Every middleware in `httpmw` is a `func(http.Handler) http.Handler`.
`Chain` composes them with the first one outermost. This order works for
a typical web application or API:

```go
handler := httpmw.Chain(
    httpmw.RequestID(httpmw.RequestIDConfig{}),
    resolver.Middleware,
    httpmw.SecurityHeaders(httpmw.SecurityConfig{HSTS: true}),
    httpmw.NoStore("/api/", "/login", "/account"),
    httpmw.AccessLog(httpmw.AccessLogConfig{Logger: logger, Hook: metrics}),
    httpmw.Recover(logger, nil),
    httpmw.LimitBody(1<<20, nil),
)(mux)
```

Why this order:

| Position | Middleware | Reason |
| -------- | ---------- | ------ |
| 1 | `RequestID` | Everything after it, the access log included, can read the ID. |
| 2 | `Resolver.Middleware` | The access log and handlers need the client address. |
| 3 | `SecurityHeaders` | Its headers are set before `Recover` runs, so a 500 carries them too. |
| 4 | `NoStore` | Same: set before any response is written. |
| 5 | `AccessLog` | Sees the final status, including the 500 `Recover` writes. |
| 6 | `Recover` | Inside the access log, so a recovered panic is logged as a 500. |
| 7 | `LimitBody` or `LimitBodyFunc` | Applies to every handler; it does not replace the request. |

The first four replace the `*http.Request` (they add values to its
context). `AccessLog` must come after them and directly before the
`http.ServeMux`, with only `Recover` and `LimitBody` in between:
`ServeMux` writes the matched pattern into the request it receives, and
the access log can only read it from the same request value. If a
middleware between them calls `r.WithContext`, the record's `Pattern` is
empty.

## Request IDs

`RequestID` makes a new ULID for every request, puts it in the context and
sets `X-Request-ID` on the response:

```go
logger.InfoContext(ctx, "item created", "request_id", httpmw.RequestIDFrom(ctx))
```

An `X-Request-ID` sent by the client is ignored by default: any client
could choose it and make its requests look like someone else's in the
logs. Behind a gateway you control that sets the header, use
`RequestIDConfig{TrustIncoming: true}`; values longer than 64 characters
or with characters other than letters, digits, `.`, `_` and `-` are
still replaced. `RequestIDConfig.New` replaces the generator, for example
with a typed `ulid.ID`:

```go
httpmw.RequestIDConfig{New: func() string { return ulid.NewID[Request]().String() }} // "req_01jgz..."
```

For background jobs, `httpmw.WithRequestID(ctx, id)` sets the same value.

## Error responses

`Recover` (a panic) and `LimitBody` (a declared oversize body) write their
own responses through an `ErrorFunc`. The default, `httpmw.Problem`,
writes an RFC 9457 problem document:

```json
{"type":"about:blank","title":"Internal Server Error","status":500}
```

Pass your own function to use the application's error envelope:

```go
writeError := func(w http.ResponseWriter, r *http.Request, status int) {
    api.WriteError(w, r, api.ErrorForStatus(status))
}
httpmw.Recover(logger, writeError)
httpmw.LimitBody(1<<20, writeError)
```

A body without a `Content-Length` can only be caught while it is read: the
handler's read fails with `*http.MaxBytesError`, which it should answer
with 413:

```go
if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
    writeError(w, r, http.StatusRequestEntityTooLarge)
    return
}
```

## A larger limit for one route

A global `LimitBody` cannot be raised further in: a second `LimitBody`
around the upload handler reads through the outer one, which still stops at
its own limit (and refuses a larger `Content-Length` before the route is
reached). Put `LimitBodyFunc` in the chain instead and choose the limit per
request:

```go
limit := func(r *http.Request) int64 {
    if r.Method == http.MethodPost && r.URL.Path == "/api/import" {
        return 90 << 20 // 90 MiB
    }
    return 0 // the default below
}

handler := httpmw.Chain(
    // ...the other middleware, as above
    httpmw.Recover(logger, nil),
    httpmw.LimitBodyFunc(1<<20, limit, nil),
)(mux)
```

- A result of zero or less means the default, so a route the function does
  not know stays capped. Return `math.MaxInt64` to lift the cap.
- The function runs before `http.ServeMux` routes the request, so match on
  the method and `r.URL.Path`; `r.Pattern` is still empty. Match exact
  paths where you can: a broad prefix raises the limit for more routes than
  intended.
- The function sees the request before any authentication further in, so an
  anonymous client gets the large limit too. Refuse unauthenticated requests
  before reading the body.
- A large upload also takes longer. A server-wide `ReadTimeout` or a total
  body bound may cut it off; see [slow clients](slow-clients.md).

The request body is still streamed: the limit reserves no memory, but a
handler that reads it all with `io.ReadAll` holds that much per request.

## Panics

`Recover` logs `http panic` at error level with the panic value, the
stack, the method, the path and the request ID, and answers 500. The value
and stack never reach the client. If the handler had already started the
response, a 500 can no longer be sent: `Recover` then panics with
`http.ErrAbortHandler`, so the server closes the connection and the
client sees a broken response instead of a truncated one that looks
complete. A handler that panics with `http.ErrAbortHandler` itself is left
alone.

Before `onError` writes the 500, `Recover` removes the headers that
described the half-written response (`Content-Type`, `Content-Encoding`,
`Content-Length`, `ETag`, `Set-Cookie` and similar), so the problem body
decodes and no half-finished cookie reaches the client.

## Access logs and metrics

`AccessLog` writes one record per request after it finishes:

```text
level=INFO msg="http request" method=GET path=/items/7 pattern="GET /items/{id}" status=200 bytes=4 duration_ms=1.5 request_id=01JGZB8K7Q client_ip=203.0.113.7
```

The query string, headers and bodies are never logged. Requests with
status 500 and above, and requests whose handler panicked through the
access log, are logged at error level; `AccessLogConfig.Level` changes
that, for example to drop health checks:

```go
Level: func(rec *httpmw.Record) slog.Level {
    if rec.Pattern == "GET /healthz" {
        return slog.LevelDebug - 1 // below the logger's level: not logged
    }
    return httpmw.DefaultLevel(rec)
},
```

Set `AccessLogConfig.ECS` to log with Elastic Common Schema field names
(`http.request.method`, `url.path`, `http.route`,
`http.response.status_code`, `http.response.body.bytes`,
`http.request.id`, `client.ip`) and the duration as integer nanoseconds in
`event.duration` instead of `duration_ms`. `panicked` and `hijacked` keep
their names.

`AccessLogConfig.Hook` receives a copy of the `Record` for metrics;
changing it does not affect the log line. Label by
`rec.Pattern` (bounded) and never by `rec.Path` (unbounded); an empty
pattern means no route matched. `AccessLogConfig.Now` injects a clock for
tests.

The log line carries the raw request path. When path segments hold secrets
(`/reset/{token}`, `/invite/{code}`), set `AccessLogConfig.RedactPath` to
return the matched pattern or a masked path; the record, the hook and the log
then never see the raw one. `Recover`'s panic record also logs the path.

## Writing your own middleware

`httpmw.NewStatusWriter(w)` wraps a `ResponseWriter` and records the
status and body size. It keeps `Flush`, `Hijack`, `ReadFrom` (sendfile)
and `http.ResponseController` working, so streaming responses and
WebSocket upgrades pass through (hijacking is forwarded). Wrapping a `*StatusWriter` again returns
it unchanged, so stacked middleware share one record.
