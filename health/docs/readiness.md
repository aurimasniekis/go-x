---
title: Readiness checks and shutdown
weight: 10
summary: Choose required and optional checks, give failures public codes, wire the checker into startup and graceful shutdown, and feed metrics from Snapshot.
---

A service answers two questions. **Liveness** (`/healthz`): is the
process able to serve at all? An orchestrator restarts it when the answer
is no, so liveness runs no checks: a database outage must not cause a
restart loop. **Readiness** (`/readyz`): should this instance get
traffic now? Load balancers and orchestrators take it out of rotation
while the answer is no.

## Flag checks

`health.Flag(name, code, ok)` is an optional check that fails with `code`
while `ok()` returns false: a "warmed up" bit, a feature switch. Set
`Required` on it to fail readiness instead of degrading it.

```go
checker.MustAdd(health.Flag("cache.warm", "cache_cold", warm.Load))
```

## Required and optional checks

```go
checker := health.New()
err := checker.Add(
    // Required: without the database nothing works, so fail readiness.
    health.Check{Name: "db", Required: true, Timeout: time.Second, Func: db.PingContext},
    // Optional: search can be down while everything else works.
    health.Check{Name: "search", Func: search.Ping},
)
```

A failing required check makes the report `failed` (HTTP 503). A
failing optional check makes it `degraded`, which answers 200 by
default so a degraded instance keeps serving and stays visible to
operators. Use `health.WithDegradedStatus(503)` when a degraded instance
should leave the load balancer instead.

Only register dependencies the instance cannot work without as required.
An integration that is merely configured (a payment provider, a webhook
target) belongs on a status page or as an optional check: its outage
should not take every instance out of rotation at once.

Names are public and end up as metrics labels: lowercase segments joined
by dots (`db`, `disk.data`, `upstream.billing-api`). `Add` returns
`ErrInvalidCheck` for anything else and `ErrDuplicateCheck` for a name
used twice; `MustAdd` panics instead, for wiring in `main`.

## Public codes and details

The readiness endpoint is usually unauthenticated, and error text often
names files, hosts and addresses. So each result carries a short code,
and the error text is the detail:

```go
func checkStore(ctx context.Context) error {
    switch err := store.Ping(ctx); {
    case err == nil:
        return nil
    case errors.Is(err, store.ErrBusy):
        return health.Degrade("store_busy", err) // degraded, even though required
    default:
        return health.Fail("store_down", err)
    }
}
```

A plain error gets `check_failed`; the checker itself uses `timeout`,
`canceled` and `panic`. Codes are lowercase identifiers of up to 32
bytes; an invalid code is reported as `check_failed`.

Details show up in three places only: the `Details` handler (mount it
behind authentication), the logs (`WithLogger` logs each check when it
starts failing and when it recovers, not on every request) and the public
handler when `WithDetails` is set, which is for development.

## Startup and shutdown

```go
func run(ctx context.Context) error {
    checker := health.New(health.WithLogger(log))
    mgmt := &http.Server{Addr: "127.0.0.1:9090", Handler: managementMux(checker)}
    go func() { _ = mgmt.ListenAndServe() }() // readiness says "starting" meanwhile

    db, err := openDB(ctx)
    if err != nil {
        return err
    }
    checker.MustAdd(health.Check{Name: "db", Required: true, Func: db.PingContext})

    srv := &http.Server{Addr: ":8080", Handler: app(db)}
    go func() { _ = srv.ListenAndServe() }()
    checker.MarkReady()

    <-ctx.Done()                // SIGTERM
    checker.MarkStopping()      // readiness: 503 "stopping"; liveness still 200
    time.Sleep(5 * time.Second) // optional: let load balancers notice
    shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    return srv.Shutdown(shutdownCtx)
}
```

Until `MarkReady` the checker reports `starting` and runs no checks;
after `MarkStopping` it reports `stopping` for good. Checks may be
added at any time; the next evaluation includes them.

## Timeouts, hung checks and caching

Checks run concurrently, each with its own timeout (`Check.Timeout`,
else `WithTimeout`, else 2s), so one evaluation takes as long as the
slowest check at most. A check should return when its context ends; one
that does not is abandoned at the timeout, and the next evaluation waits
for it (within its own timeout) instead of starting a second copy, so a
hung dependency cannot pile up goroutines.

Evaluations are serialized and cached for 1s (`WithCacheTTL`; zero or
less disables the cache), so a flood of readiness requests runs the checks
about once a second. A request waiting for the running evaluation stops
waiting when its own context ends. When the request that triggered an
evaluation goes away mid-way, its result is neither cached nor logged.

The cache ages by the checker's clock. A fake clock that never advances
never expires it; advance the clock in tests, or use `WithCacheTTL(0)`.

## Metrics and status pages

`Snapshot` returns the last report without running anything, so it is
cheap to call from a scrape. Run `Refresh` periodically with `Run` so
the snapshot stays current even when nobody polls readiness:

```go
go checker.Run(ctx, 15*time.Second)

// In a Prometheus collector's Collect:
rep := checker.Snapshot()
for _, s := range []health.Status{health.StatusStarting, health.StatusReady,
    health.StatusDegraded, health.StatusFailed, health.StatusStopping} {
    ch <- gauge("readiness_state", s == rep.Status, string(s))
}
for _, c := range rep.Checks {
    ch <- gauge("readiness_check_ok", c.Status == health.CheckOK, c.Name)
}
```

Before the first evaluation `Snapshot` reports `unknown` with no
checks.

## Testing

Pass a fake clock with `WithClock`: anything with `Now() time.Time`
and `After(time.Duration) <-chan time.Time`, such as the go-x `clock`
module's fake clock. Cache expiry, durations and the `Run` interval then
follow the fake clock. The handlers are plain `http.Handler` values, so
`httptest.NewRecorder` is enough to test them.
