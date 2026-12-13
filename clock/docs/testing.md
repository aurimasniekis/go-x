---
title: Testing with a fake clock
weight: 10
summary: "How to inject a Clock, drive a Fake from tests, synchronize with goroutines that wait on timers without sleeps, and when to use Frozen instead."
---

Code that calls `time.Now` or `time.After` directly can only be tested by
waiting for real time to pass. Take a [`Clock`](../clock.go) instead and
tests decide what time it is.

## Inject the clock

Store the clock on the type that needs it, and default to the wall clock:

```go
type Cache struct {
    clock clock.Clock
    ttl   time.Duration
}

func NewCache(c clock.Clock, ttl time.Duration) *Cache {
    if c == nil {
        c = clock.System()
    }
    return &Cache{clock: c, ttl: ttl}
}
```

A functional option (`WithClock(c clock.Clock) Option`) works the same way
when the type already takes options. Define the interface you consume
yourself if you only need `Now`: any `clock.Clock` satisfies
`interface{ Now() time.Time }`.

## Drive a Fake

[`NewFake`](../fake.go) starts at a fixed instant; the zero `Fake` starts at
the zero time. Nothing moves until the test says so:

- `Advance(d)` moves forward by `d`; `Set(t)` jumps to `t`.
- Every timer from `After` whose deadline is at or before the new time fires,
  in deadline order, and receives its deadline (not the new time), as a real
  timer firing on time would.
- Moving the clock back is allowed and fires nothing; pending timers keep
  their deadlines.
- `After` with a duration of zero or less fires at once with the current
  time and is not counted as a waiter.

Timer channels have a buffer of one, so firing never blocks, even when no
one reads the channel any more.

## Wait for the code under test

When the code under test runs in another goroutine, advancing the clock
before it has called `After` fires nothing, and the test hangs or flakes.
Wait for it first:

```go
fake := clock.NewFake(start)
go worker.Run(ctx) // waits on fake.After(time.Minute) between jobs

if err := fake.AwaitWaiters(ctx, 1); err != nil {
    t.Fatal(err)
}
fake.Advance(time.Minute)
```

`AwaitWaiters(ctx, n)` returns once at least `n` timers are pending, or an
error wrapping `ctx.Err()` when `ctx` ends; use `t.Context()` or a context
with a deadline so a broken test fails instead of hanging. `Waiters()`
reports how many timers have not fired yet. `Clock.After` returns only a
channel, so a `Fake` never learns that a caller abandoned a timer (for
example after a canceled context): such a timer still counts in `Waiters()`
and in `AwaitWaiters(ctx, n)` until the clock reaches its deadline. Do not
use the count to assert that a canceled operation left no timer behind.

Everything on a `Fake` is safe for concurrent use, so the code under test
and the test can share it freely. Run such tests with `-race`.

## Frozen for stable output

[`Frozen`](../clock.go) always reports the same instant but runs timers on
the wall clock. Use it where output must not change between runs (golden
files, screenshots, demo data) while background loops still need to tick.
When a test needs control over timers, use a `Fake`.
