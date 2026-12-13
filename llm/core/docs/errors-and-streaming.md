---
title: Streaming, errors and losses
weight: 20
summary: "The stream event order, Collect, the Error type and its sentinels, Retry-After, ambiguous failures, and what a Loss is."
---

## Streaming

`Provider.Stream` returns an `iter.Seq2[Event, error]`. A well-formed stream
is: one `EventStart`; for each output part `EventPartStart`, any number of
`EventDelta`, `EventPartStop`; `EventUsage` anywhere; then one `EventStop`.
A failure is the error of the last item instead of a stop. Breaking out of
the loop cancels the request. An error before any event (bad request, HTTP
401) is the first item, so you can tell a failed start from a broken
stream.

Deltas append to the part at `Index`: text for text, refusal and reasoning
parts, argument JSON fragments for tool calls, payload for sealed parts.
`core.Collect(seq)` folds a stream into a `Response`; it returns the partial
response together with the error, and an error of kind protocol when the
stream ends without a stop or is malformed.

## Errors

Providers return `*core.Error` (possibly wrapped). Branch on the kind with
the sentinels and read details with `errors.As`:

```go
switch {
case errors.Is(err, core.ErrRateLimited): // see Error.RetryAfter
case errors.Is(err, core.ErrContextLength):
case errors.Is(err, core.ErrAuthentication):
}
```

`Error.Retryable()` is true for transient kinds when the request was
definitely not executed. `Error.Executed` marks ambiguous failures (a
timeout after the request was sent): repeating them could do the work
twice, so nothing in this module retries them; routers must be told to.
Messages are scrubbed of credentials by adapters (`core.Scrub`).
`core.KindForStatus` and `core.ParseRetryAfter` (seconds or HTTP date) are
the helpers adapters use.

## Losses

When a request uses something the provider cannot carry exactly, the
adapter records a `Loss` with severity approximate, drop or reject.
Approximate and drop losses are returned in `Response.Losses`. A reject loss
fails the call with a `*core.LossError` (which also matches
`ErrUnsupported`) unless `Request.AllowLosses` is set.
