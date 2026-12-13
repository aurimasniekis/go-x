---
title: State, input and stopping
weight: 20
summary: "The session state machine, the input gates, waiting, events, and the interrupt, wait and kill sequence."
---

## State

`Session.State(ctx)` classifies the terminal the core reports. `Classify` is
the pure function behind it.

| Phase | When |
| ----- | ---- |
| `starting` | running, no status reported yet |
| `idle` | the root status is idle |
| `working` | a turn runs |
| `background` | idle, but another status record (a sub-agent or background task) is working |
| `done` | a turn ended and its result is unseen; takes input like idle |
| `blocked` | waits for a person; `State.Kind` is permission, question or auth |
| `error` | the program reported an error |
| `finished` | the program ended |

`Wait(ctx, phases...)` returns the first state in the list (default: idle, done,
blocked, error or finished) and checks the current state first. `Events(ctx)`
yields the state, then every change, size and title, ending with a finished
event; a core without `events.subscribe` is polled instead.

```go
for ev, err := range s.Events(ctx) {
    if err != nil {
        return err
    }
    log.Println(ev.Kind, ev.State)
}
```

## Sending

| Gate | Types when |
| ---- | ---------- |
| `GateIdle` (default) | idle, done or background |
| `GateQueued` | also while working; Claude Code queues the message |
| `GateNone` | always, except that the core still refuses a blocked program |

The gate reads the state, then asks the core to type only if the status is
still the one seen (`SendRequest.If`); on a mismatch it looks again once. A
refusal is a `*GateError`, `errors.Is(err, interactive.ErrNotReady)`; nothing
was typed. `Keys` presses named keys without a gate, for dialogs.

## Stopping

`Interrupt` presses the stop key and reports what the core saw. `Stop(ctx,
grace)` interrupts, waits up to `grace` for the terminal to finish, then kills
it, and returns how it ended. Canceling ctx during the grace period leaves the
terminal running.
