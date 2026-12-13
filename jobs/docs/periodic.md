---
title: Periodic work
weight: 30
summary: "Run a function on an interval with panic recovery, error hooks and no overlap."
---

`jobs.Periodic(ctx, name, every, fn, opts...)` blocks, calling `fn` after
every interval until `ctx` ends, then returns nil. It suits cleanups, rollups
and polling loops that would otherwise be hand-written ticker loops.

- The wait starts when a call returns: calls never overlap and a slow call is
  not followed by a burst.
- A returned error or a panic never stops the loop. Both go to the logger
  (`PeriodicLogger`) and to the `OnError` hook; a panic also goes to
  `OnPanic` with the stack, and counts as an error wrapping `ErrPanic`.
- `RunImmediately()` calls `fn` once before the first wait.
- `PeriodicClock` injects a fake clock for tests.

```go
go jobs.Periodic(ctx, "rollup", time.Minute, engine.Tick,
    jobs.PeriodicLogger(logger),
    jobs.OnError(func(name string, err error) { failures.WithLabelValues(name).Inc() }),
)
```

Periodic is not durable: a restart resets the schedule and several processes
all run it. For work that must happen once across processes, enqueue a job
with a `DedupKey` from the Periodic function instead.
