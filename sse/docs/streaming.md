---
title: Streaming and guarding
weight: 10
summary: Send events, keep idle streams alive, resume after a reconnect and end a stream when authorization is lost.
---

## Send events

`NewWriter` sets `Content-Type: text/event-stream`, `Cache-Control: no-store`
and `X-Accel-Buffering: no`, writes the 200 status and flushes. It flushes
through `http.ResponseController`, so middleware wrappers that implement
`Unwrap` work. If nothing underneath can flush it returns `ErrNoFlush`, but the headers and
the 200 status are already written by then, so you can no longer send a
different status; just stop handling the request.

`Event(name, id, data)` omits an empty name or id. `string` and `[]byte` data
are sent as is, `nil` as an empty data line, other values as JSON. Line
breaks in data become one `data:` line each; the client joins them with
`\n`. A name or id with a line break or NUL returns `ErrInvalidField`.

## Heartbeats

Proxies drop idle connections. Run `Heartbeat(ctx, every)` in a goroutine; it
sends `: heartbeat` comments until the context ends. Frames are written
under a lock, so it is safe next to your event loop. Pick an interval well
under the proxy's idle timeout (15 seconds is typical).

## Resume after a reconnect

Browsers send `Last-Event-ID` with the id of the last event they saw.
`LastEventID(r)` returns it, falling back to the `lastEventId` query
parameter for clients that cannot set headers. Replay what came after that
id, then continue live.

## End a stream when access is lost

```go
g := sse.Guard{
    Check:  func(ctx context.Context) error { return authz.Recheck(ctx, token) },
    Signal: revocations, // optional: re-check immediately on a revocation
    Every:  30 * time.Second,
}
go func() {
    if err := g.Run(ctx, w); err != nil {
        cancel() // stop the event loop; the client got a final "end" event
    }
}()
```

When `Check` fails, `Run` sends `event: end` with data
`{"reason":"unauthenticated"}`, `"forbidden"` or `"error"` and returns the
check error. Return `sse.ErrUnauthenticated` or `sse.ErrForbidden` (wrapped is
fine) to pick the reason. Clients should not reconnect blindly after an
`end` event: re-check the session first.

Each receive on `Signal` runs a check immediately and restarts the `Every`
interval, so a busy signal channel postpones the periodic check.

## Testing

`WithClock` takes a `clock.Fake`: advance it to fire heartbeats and guard
ticks without sleeping.
