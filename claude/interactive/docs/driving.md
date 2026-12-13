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

`GateIdle` and `GateQueued` refuse the `error` phase: the program reported an
error and what it takes next is not known to this package, so nothing is typed
over it. Look at the screen, then send with `GateNone` (or press keys) if
input is right.

## Waiting for a turn

`Send` returns as soon as the core took the text; Claude Code has not reported
`working` yet, so the status is still the idle one from before. `Wait` right
after `Send` therefore returns at once with the old state. `Send` returns the
state the message went into; give its `Turn` to `WaitTurn`:

```go
sent, err := s.Send(ctx, "run the tests", interactive.GateIdle)
if err != nil {
    return err
}
st, err := s.WaitTurn(ctx, sent.Turn, interactive.PhaseIdle, interactive.PhaseBlocked)
```

The turn counter goes up when a turn ends, so `WaitTurn` skips idle, done and
background states at or below `sent.Turn` and returns the state the session
settled in after the turn. Blocked and finished states are returned at
any turn: they need attention now. An error state ends a turn like idle does,
so one the session was already in when the message went in (possible with
`GateNone`) is skipped too. A message that starts no turn (a slash
command that only prints) never satisfies `WaitTurn`: bound it with a context
timeout.

`Send` takes the turn and phase from the core's report of the moment the text
went in, so a turn that ran while the core held the text back does not count.
A message sent into a working session (`GateQueued`, or `GateNone` while working;
`sent.Phase` is `working`) is queued behind the running turn, and the end of
that turn satisfies `WaitTurn(sent.Turn)` before the queued message runs. Wait
past the next turn: call `WaitTurn` again with the `Turn` of the state it
returned, or watch the screen.

## Stopping

`Interrupt` presses the stop key and reports what the core saw. `Stop(ctx,
grace)` interrupts, waits up to `grace` for the terminal to finish, then kills
it, and returns how it ended. Canceling ctx during the grace period leaves the
terminal running. If the core cannot deliver the interrupt (it fails with
anything but a finished terminal), `Stop` kills at once instead of waiting.
