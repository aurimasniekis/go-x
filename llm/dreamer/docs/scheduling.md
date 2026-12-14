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
collection. Across `Dreamer` values and processes, the rules still hold
(one open proposal per collection, one decision per proposal; see
[State](#state)), but a dream that loses the race is discarded with
`ErrBusy` after its backend ran and was paid for. So run one dream per
collection at a time anyway.

## State

Proposals, feedback and evidence cursors live in one collection of the same
store: `dreamer` by default (`WithStateScope`). Each dreamed collection
gets a directory named after its scope, with `+` between segments:

- `project+demo/state.json` holds everything that changes: each proposal's
  status and feedback, and the evidence cursors;
- `project+demo/proposals/<id>.json` holds each proposal's body, written
  once.

Every change rewrites `state.json` with a fresh value in one commit. The
store must be created with `memory.WithRejectStale`, so two writers that
start from the same state conflict on it: the first commit wins, and the
second fails with `memory.ErrConflict` and writes nothing. The second
writer waits a short, growing, jittered time, reads the new state and
applies its change again, where the checks run again (is a proposal open, is
this proposal still open). It gives up after 8 tries with `ErrBusy` (which
also wraps `memory.ErrBusy`). A store that merges instead is reported with
`ErrInvalidOption` the first time it merges a state commit.

The state collection is an
ordinary llm/memory collection, so it has history, any backend works for it,
and `Collection.Maintain` applies retention to it like any other.

The state collection holds proposals with note content and evidence
excerpts. Keep it where you keep the memory itself.
