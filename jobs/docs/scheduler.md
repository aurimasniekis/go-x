---
title: Scheduler
weight: 35
summary: "Named periodic jobs that can be listed and started by hand, never running twice at once."
---

A `jobs.Scheduler` runs a fixed set of periodic tasks in memory. Use it
instead of several [Periodic](periodic.md) loops when something (an admin page,
a command) has to list the jobs or run one now.

```go
s, err := jobs.NewScheduler([]jobs.Task{
    {Name: "purge", Description: "Delete old rows", Every: time.Hour, Run: purge},
    {Name: "rollup", Every: time.Minute, Run: rollup},
}, jobs.WithSchedulerLogger(logger))
if err != nil { ... } // empty or duplicate name, interval <= 0, nil Run

go s.Run(ctx)

err = s.Start("purge") // returns at once; the run happens in the background
for _, st := range s.Status() { ... }
```

## Scheduling

- The first run of a task is one interval after `Run` begins.
- The next one is an interval after the previous run returned, whether it was
  scheduled or started by hand.
- One task never runs twice at once; different tasks run in parallel.
- A returned error or a panic counts in `Failures`, goes to the logger and to
  `LastError`, and the schedule goes on. A panic's error starts with
  `jobs: panic`.

## Start

| When | Result |
| ---- | ------ |
| the task is idle and `Run` is active | `nil`: the run will happen |
| the task is running or about to | `ErrRunning` |
| before `Run`, during shutdown, after `Run` returned | `ErrNotRunning` |
| unknown name (checked first) | `ErrNotFound` |

## Shutdown

Each task gets `Run`'s context. When it ends, `Run` waits for the running
tasks and returns `nil`; a task that ignores its context blocks it. A run that
`Start` accepted just before the context ended still happens, with that ended
context.

## Status

`Status` lists the tasks in the order given: name, description, interval,
`LastRun`, `NextRun` (zero while the task runs or the scheduler does not),
`Duration` of the latest finished run, `LastError` (empty after a success),
`Running`, `Runs` (finished runs) and `Failures`.

Nothing is stored: a restart resets the schedule and the counts, and several
processes each run every task. Tests pass a fake clock with
`WithSchedulerClock`.
