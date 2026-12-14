---
title: Missed runs and policies
weight: 30
summary: "Decide what to run after downtime with Skip, Once and CatchUp(n), what Missed returns and how to separate late runs from on-time ones."
---

When a scheduler was stopped, several occurrences may have passed.
[`Missed`](../missed.go) answers which of them to run, given the last one
you handled.

```go
s, _ := cron.Parse("0 * * * *", "UTC")
runs := cron.Missed(cron.CatchUp(3), lastHandled, now, s)
for _, at := range runs {
    enqueue(at) // oldest first
}
```

## Policies

| Policy | Returns |
| ------ | ------- |
| `cron.Skip` (zero value) | nothing |
| `cron.Once` | the most recent missed occurrence only (same as `CatchUp(1)`) |
| `cron.CatchUp(n)` | the `n` most recent missed occurrences, oldest first; `n < 1` is `Skip` |

Missed occurrences are those strictly after `last` and not after `now`.
A zero `last` (`time.Time{}`, the schedule never ran) or a very old one is
fine: every occurrence up to `now` counts as missed, the policy keeps only
the latest, and the work done does not grow with the length of the outage.
`Missed` returns nil when there are none or when `now` is not after `last`.

## Late versus on time

`Missed` does not know how late is too late. A scheduler that wakes up one
second after an occurrence should run it normally, not as a "missed" run.
Pass a `now` that already includes your grace period:

```go
const grace = time.Minute
missed := cron.Missed(policy, lastHandled, now.Add(-grace), s)
onTime := s.Upcoming(now.Add(-grace), 1) // due now, if any
```

Whatever you handle, record it as the new `last` so the next call starts
after it. The occurrences you decline (the part of the window a policy does
not return) are simply dropped.

## Limits

`Missed` looks backwards from `now`, so the result is always the latest
occurrences however long the outage was. `cron.MaxScan` only bounds the work
done at a time, and a `CatchUp` count above it is treated as `MaxScan`.

Daylight saving changes follow the rules in [dst.md](dst.md).
