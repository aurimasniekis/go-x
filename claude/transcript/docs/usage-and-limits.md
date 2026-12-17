---
title: Usage and limits
weight: 20
summary: "Fold records into per-model token usage and Claude's own cost estimate, follow usage limits through set, wrap-up and clear, and resume after a restart."
---

## Token usage

```go
usage, err := transcript.SumUsage(scanner.All())
for model, c := range usage.Models {
    fmt.Println(model, c.Input, c.Output, c.CacheCreation, c.CacheRead)
}
```

Claude Code writes an assistant message again and again while it
streams, each time with the usage so far. `SumUsage` therefore keeps the
**last usage per message ID** and adds those up per model. Records with
no message ID are counted as they come. `Usage.CostUSD` is Claude's own
estimate (the last `totalCostUSD` seen), `nil` if none was written;
`UnknownModelCost` means a model could not be priced, so the figure is
a lower bound.

Claude Code also writes `cost-state` records with its own per-model
totals (tokens, thinking tokens and cost). `Usage.Reported` holds those of
the last one seen, `nil` if there was none: `ModelUsage` has
`Tokens`, `Thinking` and `CostUSD`. It is kept apart from `Models`
because cost-state is written late and can count requests that have no
assistant record, so the two need not match. `UsageState` carries it, so
a restored counter keeps it. On the record itself it is
`Record.ModelUsage`.

`SumUsage` counts what it is given, with a fresh state. To count a
session over several scans, keep one `UsageCounter` and `Feed` (or
`Scan`) every scan into it; it remembers the last usage per message ID,
so a message whose records fall into different scans is still counted once.

```go
var counter transcript.UsageCounter
// each poll:
if err := counter.Scan(scanner.All()); err != nil { return err }
usage := counter.Usage() // the whole session so far
```

The counter holds one small entry per message ID, so it grows with the
session (and so does its `State`); usage that is all zero (such as
API-error records) is ignored.

> **Field names.** The cost-state fields (`totalCostUSD`,
> `hasUnknownModelCost`, `modelUsage`) were checked against Claude Code
> 2.1.351; the older name `unknownModelCost` is still read. The limit
> fields (`rateLimitType`, `resetsAt`, `apiError`, `usageLimitNote`,
> `origin.kind`) were not checked against real transcripts. A missing
> field is tolerated and reads as zero, and a field of the wrong type
> reads as zero too.

## Usage limits

`LimitTracker` follows the state of the usage limit through the records:

| Record | Effect |
| ------ | ------ |
| `apiError: usage_limit_reached` | Sets a limit; its kind is the `rateLimitType` (such as `five_hour`) or `usage_limit`. `ResetsAt` is the record's `resetsAt`. |
| `usageLimitNote: wrap_up` | Sets the `wrap_up` limit (Claude is finishing on a grace allowance) unless a hard limit is already set. |
| `origin.kind: auto-continuation` | Clears the limit. |
| Assistant record with token usage | Clears a hard limit. Does not clear `wrap_up`, whose own turn uses tokens. |

```go
var t transcript.LimitTracker
t.NotBefore = resumedAt // ignore records from before a resume
err := t.Scan(scanner.All())
if l, ok := t.Limit(); ok {
    // l.Kind, l.ResetsAt (may be nil), l.Since
}
```

`NotBefore` drops records stamped earlier, so a session that was
resumed after a limit does not report the old one.

### Resuming after a restart

Store one offset, `scanner.Offset()`, together with `tracker.State()`
(a `LimitState`) and `counter.State()` (a `UsageState`); both marshal to
JSON. After a restart, call `Restore` on each and scan from the stored
offset: nothing is replayed, and a message whose records straddle the
offset is still counted once, because the counter state remembers the
last usage per message ID. `WithMaxBytes` can be used freely.

Do not keep only the offset and start a fresh `UsageCounter` there: a
message that began before the offset would be counted again from its
later records, on top of what was counted before.

```go
saved, usageSaved := tracker.State(), counter.State() // store with scanner.Offset()
// ... later, in a new process:
var tracker transcript.LimitTracker
var counter transcript.UsageCounter
tracker.Restore(saved)
counter.Restore(usageSaved)
scanner := transcript.NewScanner(f, savedOffset)
```

`NotBefore` and `Classify` are settings, not state: set them again.

### Your own limit markers

Some limits are not marked by Claude Code, for example an error text
passed on by an API gateway. Set `Classify` to recognize them:

```go
t := transcript.LimitTracker{Classify: func(r transcript.Record) (string, bool) {
    if r.Message != nil && strings.Contains(r.Message.Text(), "quota exhausted") {
        return "gateway", true
    }
    return "", false
}}
```

`Classify` sees every record that passes `NotBefore`, before the
built-in rules.
