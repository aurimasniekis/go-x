---
title: Errors and cancellation
weight: 80
summary: "Tell refusals from the core, arguments rejected before sending and lost connections apart, and know what canceling a context does to each call."
---

Errors from this package fall into four groups, and each calls for a
different response:

| Group | How to recognise it | Typical response |
| ----- | ------------------- | ---------------- |
| The core refused the call | `*core.Error`; `core.KindOf(err)` is not empty | Branch on the kind: retry, report, or give up. |
| Rejected before sending | wraps `ErrInvalid` or `ErrUnsupported` | A bug in the caller, or a core too old for the method. Do not retry. |
| The connection is gone | wraps `ErrConnectionLost` or `ErrClosed` | Dial again (there is no automatic reconnect). |
| Your context ended | `errors.Is(err, context.Canceled)` or `context.DeadlineExceeded` | Stop; see below for what the core still does. |

## Errors from the core

When the core answers with an error, methods return it as a
`*core.Error`, unwrapped:

```go
_, err := c.Send(ctx, core.SendRequest{Terminal: "review", Text: "continue"})
if e, ok := errors.AsType[*core.Error](err); ok {
    log.Printf("%s failed: %s: %s (hint: %s)", e.Method, e.Kind, e.Message, e.Hint)
}
```

| Field | Meaning |
| ----- | ------- |
| `Method` | The JSON-RPC method, such as `terminal.send`; for `CLI`, the hc command line. |
| `Kind` | The stable machine-readable kind: branch on this. |
| `Code` | The JSON-RPC code: -32000 for most kinds, -32602 for `invalid_params`, -32603 for `internal`. |
| `Message`, `Hint` | For people. `Hint` suggests what to do next and may be empty. |

`Error()` reads `core: METHOD: KIND: MESSAGE (HINT)`. `KindOf(err)`
returns the kind of the first `*core.Error` in a chain, or `""`, which
makes switches short:

```go
switch core.KindOf(err) {
case "":
    // not from the core: see the other groups
case core.KindNotFound, core.KindFinished:
    // the terminal is gone or done: nothing left to send to
case core.KindBlocked:
    // a dialog is open: read the screen, then answer it or Send with Force
case core.KindUnavailable, core.KindUnreachable:
    // a machine's line is down: try again later
default:
    return err
}
```

Every method's doc comment lists the kinds the core documents for it.
The ones you will meet most:

| Kind | When |
| ---- | ---- |
| `KindNotFound` | No such terminal or file (a document never written is not an error: it reads as `null`). |
| `KindNameTaken` | `Run` with a `Name` a live terminal has; `AddMachine` or `RenameMachine` with a taken name. |
| `KindFinished` | Typing into, attaching to or putting a file beside a finished terminal. |
| `KindLive` | `Remove` on a live terminal: kill it first. |
| `KindBlocked` | `Send` while the program is blocked, without `Force`. |
| `KindStatusMismatch` | `Send` whose `If` did not match. |
| `KindConflict` | `SetDoc` with a stale version: read again and retry. |
| `KindEditFailed` | `EditFile` whose `Old` was not found exactly once, or edits overlapped. |
| `KindNotText` | `ReadFile` or `EditFile` on a binary file. |
| `KindSpawnFailed` | The program could not start (`Run`, `Exec`). |
| `KindMachineUnknown`, `KindUnavailable`, `KindUnreachable`, `KindHCMissing`, `KindNeedsUpdate` | Problems reaching an added machine; see [machines](machines.md). |
| `KindDenied` | The connection is not allowed to do this. |
| `KindInvalidParams` | The core rejected the arguments. |
| `KindCancelled` | The core canceled the call (the value is spelled the core's way). |

Kinds the core adds later pass through as `ErrorKind` strings, so a
`default` branch is always needed.

## Rejected before sending

Some mistakes are caught without a round trip:

- `ErrInvalid`: an argument this package can check: an attach or resize
  size outside 1 to 65535, `Keys` with no keys, `Put`, `WriteFile` or
  `Exec` input over its 8 MiB limit, a document that is not JSON or over
  1 MiB, a malformed `Report`, an invalid session or template name, a
  `Home` without an absolute directory or with the `default` session, a
  `Config` or `Template` that would not read back.
- `ErrUnsupported`: the core did not list the method (or the feature,
  such as `restart_environment` for `RestartServer` with an
  environment) in `hello`, or this platform cannot do it, such as
  `DialSocket` outside Unix. `Client.Call` skips the check and sends
  anyway; the core then answers with `KindUnknownMethod`.

Both are wrapped with the method name; test them with `errors.Is`.

## Connection errors

`ErrConnectionLost` means the connection ended without `Close`: the
core stopped or restarted, the SSH line dropped, or the core sent
something unreadable. Pending calls, streams and subscriptions all fail
with it, wrapped together with the cause, and `Client.Done` is closed.
`ErrClosed` means you closed the Client (or the Stream or Subscription
you are reading). Neither recovers: dial a new Client, and take a fresh
snapshot if you follow events (sequence numbers restart with each core
process). See [connecting](connecting.md) for a reconnect loop.

Dialing has its own errors: `ErrNotRunning` (nothing listens; with
`WithNoAutostart`, no endpoint on the target), `ErrEndpoint` (an
unusable hc-tcp1 record or socket link), `ErrSocketPath` (the path is
too long for a Unix socket), `ErrProtocol` (the core did not complete
the handshake as expected), `hostexec.ErrNotFound` (herdr-core is not
installed on the target) and hostexec's transport errors.

`ErrProtocol` after the handshake means a reply or frame broke the
protocol, such as a result that does not decode or an event line that
is not JSON. It points at a version mismatch or a bug; report it.

## Cancellation

Every method takes a context. When it ends before the reply, the call
returns the context's error, wrapped (`errors.Is(err,
context.Canceled)` works), and the Client sends `$/cancelRequest` to the
core. What the core then does depends on the method:

| Method | On cancel |
| ------ | --------- |
| `Wait`, `Exec`, `Put`, `WaitNetworkLogin` | Aborted. `Exec` ends the program and everything it started; `Put` aborts the transfer. |
| `Send`, `Run` with `Wait` | Canceled cooperatively: text already being typed is finished, and a started program keeps running. |
| everything else | Runs to completion on the core; only your wait for the answer ends. |

So canceling never kills a terminal: use `Kill` or `Interrupt` for that.
A context deadline on `Wait` turns a long wait into an error; prefer
`WaitRequest.Timeout`, which returns a check-in result instead (see
[terminals](terminals.md)).

Streams and subscriptions: the context of `Stream.Next` or
`Subscription.Next` only bounds that one read; the stream stays open.
`Stream.Read` takes no context, so stop a blocked `Read` by closing the
Stream or the Client. `Close` on a Stream detaches without ending the
terminal.

Clean-up calls should outlive a canceled context:

```go
defer cli.StopServer(context.WithoutCancel(ctx))
```

## Errors that are results

Some outcomes look like failures but are not errors, by design:

- `Wait` (and `Run` or `Send` with `Wait`) reaching its timeout: `Ended`
  is false.
- `Exec` of a program that exits nonzero, is killed or times out:
  `Code`, `Signal` and `TimedOut` say so.
- `Interrupt` that did not stop the program: `OutcomeStillWorking`.
- A stream ending because the terminal ended: `io.EOF`, with `End`
  saying why. Writing to it afterwards fails with `ErrStreamEnded`
  (also `io.ErrClosedPipe`): attach again.

The [`KindOf` example](examples.md) shows these checks running against
a scripted core.
