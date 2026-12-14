---
title: Correlation attributes and trace IDs
weight: 10
summary: "Carry a request ID or job name in the context, have every record include it at the top level, and add trace IDs from a tracer."
---

Pass attributes down with the context instead of threading a logger:

```go
func middleware(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        ctx := logger.WithAttrs(r.Context(), slog.String("request_id", newID()))
        next.ServeHTTP(w, r.WithContext(ctx))
    })
}

// anywhere below:
slog.InfoContext(ctx, "loaded account", "id", id)
```

Rules:

- Attributes are only added by the `Info`/`InfoContext` family that receives
  the context. `log.Info(...)` without a context cannot see them: use the
  `...Context` methods.
- They are added at the **top level**, also after `log.WithGroup("db")`, so a
  field such as `request_id` is always found under the same key.
- `WithAttrs` never modifies the parent context. Adding a key that exists
  replaces it, keeping its position; empty attributes are ignored.
- `Attrs(ctx)` returns a copy for code that needs the values, for example to
  put the request ID in a response header.

## Capping value length

`WithMaxCorrelationLen(n)` truncates string values added from `WithAttrs` and
`WithTraceIDs` to `n` bytes, never splitting a UTF-8 character, so a client
supplied request ID cannot bloat every record. The default is no cap.

## Trace IDs

`WithTraceIDs` takes a function from context to trace and span ID strings.
The module has no tracing dependency; with OpenTelemetry:

```go
logger.WithTraceIDs(func(ctx context.Context) (string, string) {
    sc := trace.SpanContextFromContext(ctx)
    if !sc.IsValid() {
        return "", ""
    }
    return sc.TraceID().String(), sc.SpanID().String()
})
```

Empty strings are omitted. The keys are `trace_id` and `span_id`, or
`trace.id` and `span.id` with `WithECS`. The function runs for every record, so
keep it cheap.
