---
title: Freshness
weight: 10
summary: Choose the maximum age, demand more for one operation, report convergence, and know the limits.
---

A [`Value`](../value.go) serves a snapshot only while it is recently
confirmed. A load confirms the snapshot when it returns a newer one, the same
one, or `ErrUnchanged`.

## Age

The age is the time since the **start** of the last confirming load, measured
with the configured clock. Counting from the start means that a slow load does
not make an answer look newer than it is; a load that takes longer than the
maximum age yields nothing that can be served.

| Age | `Get` |
| --- | --- |
| never loaded | `ErrNotLoaded` |
| 0 up to and including the maximum age | the snapshot |
| above the maximum age | `ErrStale` |
| negative (the clock went backwards) | `ErrStale` |

Staleness sticks. Once `Get`, `Status` or a failed load has found the age
above the maximum or negative, the snapshot is not served again until a load
confirms it, even if the clock is set back into range. Missing the stricter age
of one `GetFresh` does not do this.

A load that finishes after its timeout does not end staleness either: its
answer applies, but the snapshot stays stale until a load finishes in time. The
first to find a snapshot stale kicks `Run`, so that does not have to wait for
the next interval.

The maximum age limits how long a value is used **without confirmation**. It
never delays an update: a new snapshot is served as soon as it is loaded.

## Choosing the settings

| Option | Default | Meaning |
| --- | --- | --- |
| `WithMaxAge` | 1 minute | how long an unconfirmed value is served |
| `WithInterval` | maximum age / 4 | wait after a successful load, shortened by up to a fifth at random |
| `WithBackoff` | 1s doubling up to the interval | wait after failed loads |
| `WithLoadTimeout` | 10s | longest one load may take, and longest wait for one |

A shorter maximum age notices a broken source sooner and rides out shorter
outages. Keep the interval plus the usual load time well below the maximum
age, or the value goes stale between two good loads.

## The age, for code that uses the value

`value.MaxAge()` is the configured maximum age. It does not change, and no
loader or source can change it. It is for code that keeps acting on a value,
such as on open connections, and has to look again before the value goes stale:
without another confirmation, `Get` serves the snapshot no later than
`value.Status().ConfirmedAt.Add(value.MaxAge())`. It is an upper bound: the
value can go stale earlier, as described above.

A consumer can recognize the method, as an
`interface{ MaxAge() time.Duration }`, and may then check open work as rarely
as this age. Upgrading this module can therefore make such a consumer check
less often than before.

[network/egress](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/egress#AgedSource)
does this since 0.3.0: a `*live.Value` is an `AgedSource` without `egress.Aged`, and
an open flow that was decided again every second may now be decided again only
when its rules would go stale, at most a minute later by default.

- With gateway/core before 0.3.2, that interval also replaces a shorter
  `gateway.WithRevalidate`. If you use network/egress with a shorter interval
  of your own, upgrade to gateway/core 0.3.2 or later.
- `egress.WithRevalidate` sets the longest interval on the side of
  network/egress.

## One operation that needs more

```go
// Asks the source unless it confirmed the value within the last 5 seconds.
snapshot, err := value.GetFresh(ctx, 5*time.Second)

// Always asks: the answer includes every change made before this call.
snapshot, err = value.GetFresh(ctx, 0)
```

`GetFresh` cannot loosen the configured maximum age. Its load starts after the
call, and callers that arrive together share it. After a slow load the
confirmation can be older than the age asked for, but it includes every change
made before the call. `GetFresh` gives up when `ctx` ends or after the load
timeout, even if the loader ignores its context. A caller that gives up does
not shorten the time of the load it waited for. On failure it returns no snapshot: the error matches `ErrStale` (or `ErrNotLoaded`) and
the cause.

## Reporting convergence

```go
status := value.Status()
// status.Revision, status.Sequence: the version this process holds
// status.ConfirmedAt: when the source last confirmed it
// status.Fresh: whether Get would serve it
// status.LastError, status.Failures: why loads are failing
```

A process cannot tell what others hold. To be sure that no process still uses
an old version, collect these from each, or wait for the maximum age after the
change and for the operations already running to end.

## Limits

- The age depends on the clock. `clock.System` reads the wall clock: a clock
  set backwards by less than the current age makes the value look younger than
  it is, by as much. Only a negative age is detected. A clock set forwards
  makes the value stale early.
- Staleness sticks only once something has seen it. A step back and forward
  again with no `Get`, `Status` or failed load in between leaves no trace.
- A snapshot returned by `Get` stays with the caller. Its age is checked when
  it is returned, not while it is used, so long-running work must ask again.
- A confirmation is only as good as the loader: one that answers from a cache
  confirms the cache.
