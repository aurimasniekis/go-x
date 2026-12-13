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

`SumUsage` counts what it is given: to count a session over several
scans, either keep one `Usage` per scan and add the counts, or scan from
offset 0.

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

Store `ResumeOffset()`, not the scanner's offset. While a limit is in
effect it is the start of the record that set it, so a tracker started
from there sees the limit again; with no limit it is the end of the last
record fed.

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
