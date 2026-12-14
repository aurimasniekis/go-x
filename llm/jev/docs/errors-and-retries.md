---
title: Errors and retries
weight: 20
summary: "How service failures map to core error kinds, the typed validation error, and which failures are retried."
---

## Error values

Service and transport failures are `*core.Error` values from `llm/core` with
`Provider` set to `"jev"`. Match the kind with `errors.Is` and read details with
`errors.As`:

```go
res, err := c.Decide(ctx, state, questions...)
var ce *core.Error
switch {
case errors.Is(err, core.ErrRateLimited):
    errors.As(err, &ce) // ce.RetryAfter
case errors.Is(err, core.ErrContextLength):
    // shorten the state, or use jev.WithLongContext(true)
case errors.Is(err, core.ErrAuthentication):
    // bad or missing key
}
var ve *jev.ValidationError
if errors.As(err, &ve) {
    for _, i := range ve.Issues {
        log.Println(i.Loc, i.Message)
    }
}
```

| Status | Kind |
| ------ | ---- |
| 400, 422 | `ErrInvalidRequest`, with a `*jev.ValidationError`; `ErrContextLength` when the body says `max_tokens_exceeded` |
| 401 | `ErrAuthentication` |
| 413 | `ErrContextLength` |
| 429 | `ErrRateLimited`, with `RetryAfter` from the header |
| 529, 503 | `ErrOverloaded` |
| 504 | `ErrTimeout` (ambiguous) |
| other 5xx | `ErrUpstream` |
| no reply, or the context ended (also before the first attempt or during a retry wait) | `ErrNetwork`, `ErrTimeout` or `ErrCanceled` |
| reply not understood | `ErrProtocol` |

Mistakes caught before sending are `jev.ErrInvalidState`, `jev.ErrInvalidQuestion`
and `jev.ErrInvalidOption` (from `New`). Messages never contain the API key.

## Retries

`Decide` and `Models` try a call up to three times (`WithMaxAttempts`), waiting
with `WithBackoff` (default 0.5 s doubling to 30 s, with jitter) or the
`Retry-After-Ms` or `Retry-After` the service sent, capped at a minute. A failure is retried only
when repeating it is safe: rate limits, overload, 500 and a refused connection.
A call that may already have reached the model is *ambiguous*:
a connection lost mid-reply, 502 and 504, a reply that does not parse, a
timeout. Repeating one can bill the input tokens twice, so it is not retried
unless you set `WithRetryAmbiguous(true)`; `core.Error.Executed` tells you which
you got. Validation, authentication and context-length errors are never
retried. `WithMaxAttempts(1)` turns retries off.

Each attempt is bounded by `WithTimeout` (60 s by default) and by the context
you pass.
