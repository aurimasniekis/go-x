---
title: Ending open streams on revocation
weight: 50
summary: "Signal server-sent event and WebSocket streams when their session is revoked, with Revocations, WithRevocations and Manager.Watch."
---

Every request is authenticated when it arrives, so a revoked session is
refused on the next request. A long-lived response (server-sent events, a
WebSocket) authenticated once, at its start. `Revocations` tells such
streams to check again as soon as something they depend on is revoked,
instead of at the next periodic check.

## Wiring

```go
revs := session.NewRevocations()
m, _ := session.NewManager(store, session.WithRevocations(revs))
```

The manager notifies after `Revoke`, `RevokeID`, `RevokeIDReport`
(when it revoked something), `RevokeUser`,
`RevokeScope` and `Rotate` succeeded; the `Tx` variants notify only after
the caller's transaction commits. For other events (a grants change, a
disabled account) call `revs.Notify(session.Revocation{All: true})` or
name a user or scope.

## In the stream handler

```go
s, err := m.Authenticate(ctx, token) // or the middleware's session
if err != nil { /* 401 */ }
w := m.Watch(s)
defer w.Close()

tick := time.NewTicker(time.Minute) // backstop: expiry, idle, other processes
defer tick.Stop()
for {
    select {
    case <-w.C:
        if _, err := m.Validate(ctx, token); err != nil {
            return // revoked: end the stream
        }
    case <-tick.C:
        if _, err := m.Validate(ctx, token); err != nil {
            return // expired or idle: end the stream
        }
    case ev := <-events:
        // send ev
    case <-ctx.Done():
        return
    }
}
```

Use `Validate`, not `Authenticate`: re-checks must not count
as use, or an open tab would keep the session alive forever.

## What a signal means

A signal means **check again**, not "revoked". It can fire for unrelated
revocations: a watch created from a session authenticated before the most
recent notification fires at once, because the revocation may have
committed between `Authenticate` and `Watch`. Always re-run `Validate`
(or `Authenticate`) when it fires.

Signals coalesce: each watch holds at most one pending signal, so a burst
of revocations makes the stream check once, and `Notify` never blocks on a
slow stream. Revocations done outside this process, expiry and idle
timeout are not signaled; keep a periodic check as the backstop.

Without `WithRevocations`, `Manager.Watch` returns a watch that never
fires; closing it is still safe.
