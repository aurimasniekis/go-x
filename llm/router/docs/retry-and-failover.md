---
title: Retry and failover
weight: 10
summary: "When the router retries a candidate, when it fails over, why it never replays an ambiguous attempt, and how streams are handled."
---

## The two loops

For each request the router walks its eligible candidates in order. On each
candidate it makes up to `RetryPolicy.MaxAttempts` attempts (default 3, the
first call included; 1 turns retries off), waiting between attempts with
exponential backoff from the `backoff` module. If the candidate still fails,
the router fails over to the next one when the failure allows it.

```go
r, _ := router.New(cands,
    router.WithRetry(router.RetryPolicy{
        MaxAttempts:   4,
        Backoff:       backoff.Policy{Base: time.Second, Max: time.Minute, Jitter: 0.5},
        MaxRetryAfter: 20 * time.Second,
    }),
)
```

The zero `RetryPolicy` retries up to 3 times in total, starting at 500 ms,
doubling to at most 30 s with up to half of each delay randomly subtracted,
and waits for a `Retry-After` of at most 30 s.

## What is retried and what fails over

| Error kind | Retried on the same candidate | Failover |
| ---------- | ----------------------------- | -------- |
| `rate_limited`, `overloaded`, `upstream`, `network`, `timeout` | yes | yes |
| `protocol` | yes | yes |
| `authentication`, `permission`, `quota_exhausted`, `unsupported`, `not_found` | no | yes |
| `invalid_request`, `context_length`, `content_filter`, `canceled` | no | no |

`*core.LossError` counts as `unsupported`. Change the failover set with
`WithFailover(kinds...)` (`router.DefaultFailoverKinds()` lists the default);
with no kinds failover is off. When a provider sends `Retry-After`, the router
waits exactly that long before retrying; if it is longer than
`MaxRetryAfter` the router does not wait but fails over.

## Ambiguous attempts are never replayed

A `core.Error` with `Executed` set means the provider may have processed the
request, for example a timeout after the request was sent. Repeating it can do
the work twice and bill twice. The router therefore returns such a failure
as it is: no retry, no failover. An error that is not a `*core.Error` is
treated the same way, because nothing says it is safe.

If your requests are idempotent, opt in:

```go
router.WithRetry(router.RetryPolicy{RetryAmbiguous: true})
```

This allows replay on the same candidate and failover for the failover
kinds.

## Streams

`Stream` retries and fails over only **before the first content event**: a
part start, a delta or the stop. Events seen before that (the start event,
usage, unknown events) are held back, and are dropped if the attempt fails, so
the caller never sees two start events or a half-finished attempt. When content
arrives, the held events are delivered first and the attempt is final: a later
failure ends the stream with that error, and the candidate still goes into
its cooldown. A stream that ends without a stop event is a `protocol` error
with `Executed` set, so it is not replayed. Stopping the iteration early
cancels the request and is not an error.

The error of a call that could not be served is yielded as the first item of
the stream, as `core.Provider` requires.

## Context

When the caller's context ends, the router stops at once and returns a
`canceled` or `timeout` `*core.Error` that wraps the context's cause. It does
not retry, fail over or start a cooldown for that.

## Retry for one provider

`router.Retry(policy)` is a `core.Middleware` that applies only the retry
rules to one provider, with no failover or cooldowns:

```go
p := core.Wrap(provider, router.Retry(router.RetryPolicy{MaxAttempts: 3}))
```
