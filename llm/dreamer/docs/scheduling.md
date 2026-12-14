---
title: Scheduling
weight: 50
summary: "Deciding when to dream with Due, running dreams from cron or a job queue, and where the dreamer keeps its state."
---

The library has no timers. Hosts decide when to dream and call
`Dreamer.Run`.

## Due

```go
s, err := d.Schedule(ctx, scope) // LastRun and Open from the stored proposals
if err != nil {
    return err
}
s.LastActivity = lastAgentRun(scope) // what the host knows
s.PendingBytes = newTranscriptBytes(scope)
if dreamer.Due(s, time.Now(), dreamer.Trigger{
    Every:            24 * time.Hour,
    MinEvidenceBytes: 16 << 10,
    IdleFor:          time.Hour,
}) {
    _, err = d.Run(ctx, dreamer.Plan{Scope: scope})
}
```

`Due` is a pure function. It is false while a proposal is open, and
otherwise true when every set condition of the trigger holds.

## Running dreams

- **cron:** run the check above for each collection on a schedule.
- **A job queue:** enqueue one dream per collection with the scope as the
  deduplication key, so only one dream per collection runs at a time
  across processes.

Within one process, a `Dreamer` already serializes dreams and reviews of a
collection. Across processes that share a store, keep one writer per
collection. If two processes change one proposal at once, its file gets a
conflict sibling, which the dreamer ignores.

## State

Proposals, feedback and evidence cursors live in one collection of the same
store: `dreamer` by default (`WithStateScope`). Each dreamed collection
gets a directory named after its scope, with `+` between segments
(`project+demo/proposals/<id>.json`, `project+demo/cursors.json`). It is an
ordinary llm/memory collection, so it has history, any backend works for it,
and `Collection.Maintain` applies retention to it like any other.

The state collection holds proposals with note content and evidence
excerpts. Keep it where you keep the memory itself.
