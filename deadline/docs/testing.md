---
title: Testing with a fake clock
weight: 20
summary: Drive a Loop with clock.Fake, wait for it with AwaitWaiters and Kick, and test without sleeping.
---

`Loop.Clock` takes any `clock.Clock`, so tests use `clock.Fake` from the
`clock` module and never sleep.

```go
clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
loop := &deadline.Loop{Clock: clk}

ctx, cancel := context.WithCancel(t.Context())
done := make(chan error, 1)
go func() { done <- loop.Run(ctx, tasks...) }()

// The first round runs at once; then the loop waits on a timer.
if err := clk.AwaitWaiters(ctx, 1); err != nil { t.Fatal(err) }

clk.Advance(time.Hour) // fires the timer: the next round runs

cancel()
if err := <-done; !errors.Is(err, context.Canceled) { t.Fatal(err) }
```

- `AwaitWaiters(ctx, n)` blocks until at least `n` timers are pending. A
  re-planned loop leaves its abandoned timers behind (the fake cannot tell
  they are abandoned), so count them, or wrap the clock to record the
  duration of each `After` call: the loop calls `After` exactly once per
  round, with the wait it chose, which also tells you the round has ended.
- `loop.Kick()` starts a round without moving the clock; use it to test
  re-planning after changing what `Next` returns.
- To test backoff, make `Due` return an error and advance the clock by each
  wait: 1s, 2s, 4s with the default policy.
- Have tasks signal through channels, not sleeps, so a test knows a round ran.
