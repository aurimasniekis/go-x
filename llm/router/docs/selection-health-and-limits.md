---
title: Selection, health and limits
weight: 20
summary: "Capability filtering, priorities and strategies, cooldowns, external health sources and the token-bucket limiter."
---

## Candidates

A `Candidate` is a provider plus what you know about it. Only `Provider` is
required.

```go
router.Candidate{
    Name:         "haiku",                                   // default: provider name, plus "/model"
    Provider:     claude,
    Model:        "claude-haiku-5-5",                        // replaces Request.Model
    Capabilities: core.Capabilities{Vision: core.Yes, Tools: core.Yes},
    Pricing:      &core.Pricing{Currency: "USD", Input: "1", Output: "5"},
    Priority:     0,                                         // lower first
    Weight:       1,                                         // for the Weighted strategy
}
```

## Capability filter

The router derives what a request needs with `core.Requirements` (images,
documents, tools, structured output, reasoning, cache breakpoints, and
streaming for `Stream`) and compares it with each candidate's declared
`Capabilities`:

- a needed capability declared `core.No` skips the candidate;
- one that is `core.Unknown` keeps it, with a note in the `Decision`
  (a candidate that declares nothing at all is kept silently).

No capability or price table ships with the module; you declare what you
know, or fill `Capabilities` from a provider's `core.ModelLister`.

## Order and strategies

Candidates are grouped by `Priority` (lower first). Within a group, the
strategy decides the order:

| Strategy | Order within a priority group |
| -------- | ----------------------------- |
| `Ordered` (default) | as given |
| `RoundRobin` | rotated by one position per request |
| `Weighted` | random, proportional to `Weight`; give it `WithRand` for determinism |
| `Cheapest` | by estimated cost (about one input token per 4 bytes of text, `MaxOutputTokens` or 1024 output tokens); unpriced candidates last |

The rest of the order is the failover order. `WithSelector` replaces all of
this with your own function, which receives the candidates that passed the
filters.

## Cooldowns

A candidate whose attempts all failed with a candidate-specific error
(rate limit, quota, overload, upstream, network, timeout, authentication,
permission) is left alone for a while. The provider's `Retry-After` sets the
length; otherwise it is 30 s, or 5 min for authentication, permission and quota
failures, never more than an hour. Change this with `WithCooldown`; a success
ends the cooldown. `Router.Status(name)` shows it.

If every eligible candidate is cooling down the call fails with
`ErrNoCandidates`, which also wraps the classified error of the candidate that
recovers first (its `RetryAfter` is the time left), so
`errors.Is(err, core.ErrRateLimited)` still works.

## Health sources

Implement `Health` to take candidates out for reasons the router cannot see,
such as a quota or balance poller:

```go
type quota struct{ left func(string) float64 }

func (q quota) Health(candidate string) router.Status {
    if f := q.left(candidate); f <= 0 {
        return router.Status{Unavailable: true, Reason: "out of quota"}
    }
    return router.Status{}
}

r, _ := router.New(cands, router.WithHealth(quota{...}))
```

An `Unavailable` status with an `Until` in the past is ignored.

## Limiter

`WithLimiter` takes anything that implements `Limiter`. `NewTokenBucket(rate,
burst)` keeps one bucket per candidate name. The router asks before every
attempt (retries included) and skips a candidate that is denied, so with a
second candidate the request flows on. The router does not wait for a bucket
to refill: when every candidate is limited the call fails with
`ErrNoCandidates` and the `Decision` carries when to try again.
