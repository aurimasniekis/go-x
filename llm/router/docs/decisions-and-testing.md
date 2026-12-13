---
title: Decisions and testing
weight: 30
summary: "Reading the Decision of a call, observing routing, and testing code that uses a router with coretest fakes and a fake clock."
---

## The Decision

Every call produces a `Decision`:

| Field | Meaning |
| ----- | ------- |
| `Order` | the eligible candidates, in the order they would be tried |
| `Tried` | one `Attempt` per call to a provider: candidate, model, number, timing, error, whether it was ambiguous or committed, and what the router did next (`NextDone`, `NextRetry` with `Wait`, `NextFailover`, `NextReturn`) |
| `Skipped` | candidates not tried, with a `SkipReason` (capability, cooldown, health, limiter, selector) and detail |
| `Notes` | remarks, such as unconfirmed capabilities or a `Retry-After` that was too long |

A failed call returns a `*RouteError` that wraps the last provider error, so
`errors.Is(err, core.ErrRateLimited)` and `errors.As(err, &coreErr)` keep
working; `router.DecisionOf(err)` returns the decision. For successful calls
use `WithObserver`, which receives the decision of every call (for a stream,
when it ends):

```go
router.WithObserver(func(d router.Decision) {
    for i := range d.Tried {
        a := &d.Tried[i]
        metrics.Observe(a.Candidate, a.Err, a.Duration)
    }
})
```

Decisions are read-only snapshots; do not modify them.

## Testing code that uses a router

The router needs no network. Build candidates from `coretest.Fake` (scripted
replies and errors) and inject a clock so waits cost no time:

```go
fake := coretest.NewFake(
    coretest.Step{Err: &core.Error{Kind: core.ErrorKindOverloaded}},
    coretest.Step{Response: &core.Response{Parts: []core.Part{core.Text("ok")}, Stop: core.StopEndTurn}},
)
clk := clock.NewFake(time.Now())
r, _ := router.New([]router.Candidate{{Provider: fake}}, router.WithClock(clk), router.WithRand(func() float64 { return 0 }))

go func() { _ = clk.AwaitWaiters(ctx, 1); clk.Advance(time.Second) }()
resp, err := r.Generate(ctx, req)
```

`WithClock` takes a `clock.Clock` (the router needs both the time and timers),
`WithRand` fixes backoff jitter and `Weighted` draws, and
`RetryPolicy{MaxAttempts: 1}` switches retries off when a test is about
failover only. Give fakes distinct `ProviderName` values, or name candidates
yourself, because candidate names must be unique.

A router is a `core.Provider`, so `coretest.Conformance` runs against it: use
one candidate built from `coretest.FakeFor(scenario)`, `WithName` set to the
fake's name, retries off and cooldowns disabled.
