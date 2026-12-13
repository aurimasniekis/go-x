---
title: Stored retry schedules
weight: 20
summary: Compute next-attempt times for outbox relays, job tables and notifiers with Policy.Delay, and carry over constants from hand-written backoff functions.
---

Work that must survive a restart (an outbox row to publish, a job to run, a
notification to deliver) keeps its retry state in storage instead of a
loop: a failure count and the time of the next attempt. `Policy.Delay`
computes that time; `Retry` is not involved.

## Record a failure

`Delay(n, rnd)` is the wait after `n` consecutive failures: `n = 1` after
the first. Counts below 1 count as 1, and very large counts stay at the cap.

```go
var policy = backoff.Policy{Base: time.Second, Max: 5 * time.Minute, Jitter: 0.5}

func (r *Relay) failed(ctx context.Context, row Row, err error, now time.Time) error {
    row.Attempts++
    if backoff.IsPermanent(err) || row.Attempts >= maxAttempts {
        return r.store.MarkDead(ctx, row.ID, err)
    }
    wait, ok := backoff.RequestedDelay(err) // a server-requested delay wins
    if !ok {
        wait = policy.Delay(row.Attempts, nil)
    }
    return r.store.Reschedule(ctx, row.ID, row.Attempts, now.Add(wait))
}
```

Set the policy once, at start-up. A `Policy` is a plain value, so sharing
it between workers is safe.

The jitter matters most here: after an outage every stored row is due at
once, and without jitter they would all fail and come due together again.

## Deterministic tests

Pass a fixed `rnd` to `Delay` (`func() float64 { return 0 }` gives the full
delay), or keep `Jitter` zero in the test policy. Read the current time
from an injected clock rather than `time.Now`.

## Carry over a hand-written backoff

Most hand-written versions map onto a `Policy` directly:

| Hand-written | Policy |
| ------------ | ------ |
| `base << (n-1)`, capped at `max` | `Policy{Base: base, Max: max}` |
| A random delay in `[d/2, d]` | `Jitter: 0.5` |
| A random delay in `[0, d]` | `Jitter: 1` |
| No jitter | `Jitter: 0` (the zero value) |
| `base * 3^(n-1)` | `Factor: 3` |
| A count starting at 0 for the first failure | `Delay(n+1, rnd)` |

Jitter here only shortens a delay, so a delay never exceeds `Max`. Versions
that scale a delay up and down around `d` (for example `d * (0.8 + 0.4r)`)
match exactly with `Jitter: 1.0/3` and `Base` and `Max` 1.2 times
higher (`d * 1.2` shortened by up to a third gives `[0.8d, 1.2d]`); the
result can then exceed the original `d` by up to 20%, never `Max`.
