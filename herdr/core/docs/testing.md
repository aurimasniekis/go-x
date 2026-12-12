---
title: Testing with coretest
weight: 75
summary: "Test code that uses core against an in-memory herdr-core: terminals you play, recorded input, attach streams and events."
---

Package `coretest` is an in-memory herdr-core, the `httptest` of
`core`. A real `*core.Client` talks to it over an in-process pipe that
carries the real framed protocol, so the code under test runs exactly
as it would against hc. No hc binary, socket, network or real program
is involved.

```go
import "github.com/aurimasniekis/go-x/herdr/core/coretest"
```

## A fake core and a client

```go
func TestReview(t *testing.T) {
    fake := coretest.New(t)        // closed in t.Cleanup
    c := fake.Client(t.Context())  // a *core.Client, closed in t.Cleanup
    err := runReview(t.Context(), c)
    ...
}
```

`Client` takes `core.Option`s such as `core.WithCaller`. When the code
under test calls `core.NewClient` itself, hand it `fake.Conn()`, the
client end of a new connection.

Options of `New`:

| Option | Default | Use |
| ------ | ------- | --- |
| `WithVersion` | `coretest.Version` (the schema version) | What hello reports. |
| `WithFeatures` | `coretest.Features()` | Test code that degrades with `Client.Supports` on an older core. |
| `WithoutMethods` | none | The Client's wrappers for them return `core.ErrUnsupported`. |
| `WithClock` | fixed, 2026-01-01 UTC | Times in records (`CreatedMS`, `FinishedMS`, `StatusMS`). |
| `WithLagLimit` | `DefaultLagLimit` (4 MiB) | How far a reader may fall behind before it gets a fresh paint or snapshot. |

## Terminals: you play the program

Terminals come from the code under test (`Run`) or from the test
(`Add`, which fills in the same defaults: next address `t1`, `t2`, ...,
argv `["sh"]`, a 200x120 grid). The test then does what the program
would:

| Call | Effect |
| ---- | ------ |
| `SetStatus(term, status)` | The program's OSC 7501 root record. Subscribers hear `status`; leaving `working` counts a turn and they hear `turn`. |
| `SetRecord(term, id, status)` | Another record by id; nil removes it. |
| `SetScreen(term, text)` | What `Read` returns and what attach paints. |
| `SetTitle(term, title)` | The window title. |
| `Output(term, bytes)` | Raw output to every attached viewer. It does not change the screen. |
| `Repaint(term)` | A catch-up repaint for every viewer, as for one that fell behind. |
| `Finish(term, end)` | The program ends: `finished`, streams close with its reason. |

`OnRun` is called with each terminal `Run` creates, before the fake
answers, so the test can bring the program up (`SetStatus` idle,
`SetScreen`) before a `RunRequest.Wait` waits.

## Input: recorded, and handed to OnInput

Everything typed into a terminal is recorded and passed to `OnInput`
before the fake answers, outside its lock, so the handler can react
with any of the calls above:

```go
fake.OnInput(func(in coretest.Input) {
    switch {
    case in.Send != nil: // a message: one turn
        fake.SetStatus(in.Terminal, core.Status{State: core.StatusWorking})
        fake.SetScreen(in.Terminal, "> "+in.Send.Text+"\nDone.")
        fake.SetStatus(in.Terminal, core.Status{State: core.StatusIdle})
    case in.Interrupt: // in.Keys is ["esc"] or ["ctrl+c"]
        fake.SetStatus(in.Terminal, core.Status{State: core.StatusIdle})
    }
})
```

| Recorded | Read with |
| -------- | --------- |
| `Send` calls, as `core.SendRequest` | `Sent(term)` |
| `Keys` calls | `Keys(term)` |
| `Interrupt` calls | `Interrupts(term)` |
| `Stream.Resize` sizes | `Resizes(term)` |
| `Stream.Write` and `WriteAutomatic` bytes | `Typed(term)` |

The answers follow herdr-core's rules on the state the test set:

- `Send` refuses a `blocked` program without `Force` (`KindBlocked`)
  and a status other than `If` (`KindStatusMismatch`). `Started` is
  true when `OnInput` made it work (or finished a turn), false when it
  did not, and nil for a program that never reported status. With
  `Wait`, it waits for that turn to end (or the program to exit); a turn
  that did not start ends at once with `WaitNotStarted`.
- `Wait` returns when the program is not `working` (a program that
  never reported is working until it exits), when output printed after
  the wait began contains `Output`, or when it exits. Its `Timeout` is
  a check-in (`WaitTimeout`); without one it waits for as long as the
  call lasts. Waiting on children is not supported.
- `Interrupt` presses `esc` for a program that reports status, else
  `ctrl+c`, and reports the status right after `OnInput`: `stopped`,
  `still_working`, `exited`, or `unknown` for a program that never
  reported.
- `Kill` finishes the terminal with reason `killed`; `Remove` needs a
  finished terminal (`KindLive`).

## Attach streams

`Attach` paints the screen first, as `coretest.Paint(screen)`: home,
clear, then the text with CRLF line ends. Then each `Output` arrives
in order. Flow control is herdr-core's: the fake sends at most 256 KiB
ahead of what the reader consumed. A reader that falls more than the lag
limit behind loses the backlog and gets a fresh paint. If it is an
observer that asked for `ResizeNotifications`, a RESIZE comes first,
so `Chunk.Repaint` marks the gap.
`Repaint` does the same on demand, which is the easy way to test gap
handling:

```go
s, _ := c.Attach(ctx, core.AttachRequest{Terminal: "t1", Cols: 80, Rows: 24,
    Observe: true, ResizeNotifications: true})
fake.Repaint("t1") // s.Next: ChunkResize, then output with Repaint set
```

An active attach (not `Observe`) and `Stream.Resize` set the grid,
and observers with resize notifications get RESIZE and a fresh paint.
Observers' input is ignored, as by herdr-core. Size control is not
offered. `Finish` closes every stream after the output queued for it,
with the program's reason and exit code in `Stream.End`.

## Subscriptions

`Subscribe` returns a snapshot of the matching live terminals, then
every change the fake makes as events, in order, with rising sequence
numbers: `created`, `status`, `turn`, `title`, `size`, `labels`
(with the record when a terminal newly matches the label filter),
`keep`, `finished` and `removed`. A subscriber that falls behind gets
`missed` with a fresh snapshot. There are no heartbeats, documents,
`lost`/`restarted` or `foreground` events.

## Failures and the connection

- `FailNext(method, core.Error{Kind: ...})` fails the next call of a
  method, before the fake looks at it.
- Methods the fake does not implement are left out of hello (see
  `coretest.Methods`), so typed wrappers return `core.ErrUnsupported`.
- `Close` ends every connection, as when the core stops: clients see
  `core.ErrConnectionLost`.

Test helpers given an unknown terminal fail the test with `t.Errorf`
(safe from any goroutine). `Client` fails it with `t.Fatalf`, so call
it from the test's goroutine. A Core is safe for concurrent use.

See the [examples](examples.md) for runnable versions, and
[Attach streams, events and the View](streams-and-events.md) for the
client side.
