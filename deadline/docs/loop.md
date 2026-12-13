---
title: Running a deadline loop
weight: 10
summary: Drive several named deadlines from one timer, wake it with Kick, and understand how failed rounds back off.
---

Work that happens "at some time" (expiring approvals, sending reminders,
publishing an outbox, deleting old rows) is often done by polling every few
seconds. A `deadline.Loop` does it with one timer instead: it sleeps until
the earliest deadline of all its tasks and runs a round then.

## Describe the work as tasks

```go
task := deadline.Task{
    Name: "expire",
    Next: func(ctx context.Context) (time.Time, error) {
        return store.NextExpiry(ctx) // zero time: nothing scheduled
    },
    Due: func(ctx context.Context) (int, error) {
        return store.ExpireDue(ctx) // how many items were handled
    },
}
```

- `Due` does what is due now. It is required, and its count is only logged.
- `Next` reports the earliest time at which the task has work, or the zero
  time for none. It may be nil for a task that is only run on kicks and on
  the idle wake-up.
- `Due` must make `Next` move forward. A `Next` that stays in the past
  makes the loop run rounds back to back.

## Run it

```go
loop := &deadline.Loop{Logger: logger}
err := loop.Run(ctx, expiry, reminders) // blocks until ctx ends
```

A round runs every `Due` in the order given, then every `Next`. The first
round runs at once, so work left over from before a restart is handled on
start. The wait after a round is the earliest `Next` minus now, never
longer than `IdleWait` (default one hour), which is also the wait when
nothing is scheduled.

`Run` returns an error wrapping `ctx.Err()` as soon as the context ends. It
returns `ErrInvalidTask` for a task without `Due`, an error wrapping
`backoff.ErrInvalidPolicy` for a bad policy, and `ErrRunning` if the loop is
already running. Set the `Loop` fields before the first `Run` and leave them
alone afterwards; `Kick` may be called at any time from any goroutine.

## Wake it early with Kick

After a change that may have moved a deadline (a new row, a cancelled
reminder), call `loop.Kick()`. It never blocks, so it is fine inside a
commit hook. Kicks that arrive during a round coalesce into one extra
round; kicks made before `Run` starts are absorbed by its first round. The round re-reads every `Next`, so the timer
is re-planned for the new earliest deadline.

## Failures back off

If any `Due` or `Next` returns an error, or panics (the panic is recovered
and logged with its stack, wrapping `ErrPanic`), the round counts as failed.
The other tasks still run. The next round comes after `Policy.Delay` for the
number of consecutive failed rounds, or at the earliest deadline of the tasks
that did not fail if that is sooner, so a failing task never delays the
others. The failing task's own `Next` is not asked: its deadline is usually
still due, so waiting for it would spin. Backoff jitter uses the backoff
module's default random source and cannot be injected. A kick
ends the wait early; one successful round resets the count.

With the zero `Policy` the waits are 1s, 2s, 4s, ... up to one minute, with
no jitter. Set `Loop.Policy` for other values, for example
`backoff.Policy{Base: 5 * time.Second, Max: 5 * time.Minute, Jitter: 0.2}`.
Errors returned after the context ended are not failures.

## Kicker on its own

`deadline.Kicker` is the wake-up signal without the loop: any number of
`Kick` calls coalesce into one value on `C()`, and keys passed to `Kick` say
what changed, to be collected with `Take()`. Use it for a consumer that has
its own loop shape, for example one that works per key.

```go
var k deadline.Kicker
k.Kick("space-7") // from a producer; never blocks

for {
    select {
    case <-ctx.Done():
        return
    case <-k.C():
        for _, key := range k.Take() {
            reconcile(ctx, key)
        }
    }
}
```
