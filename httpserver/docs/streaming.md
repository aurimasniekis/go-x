---
title: Streaming and long-lived requests
weight: 30
summary: "Keep the server-wide write timeout and still serve server-sent events and long polls: per-request deadlines and ending streams with Draining."
---

Server-sent events, long polls and watch endpoints keep a response open for
minutes or hours. The tempting fix is to turn off `WriteTimeout` for the
whole server, which also removes the protection from every ordinary
handler. Two pieces make that unnecessary.

## Lift the deadline for one request

`http.ResponseController` sets deadlines on the current request only. A
zero time removes the deadline; a heartbeat loop can also push it forward on
every write, so a client that stops reading is still dropped:

```go
func events(w http.ResponseWriter, r *http.Request) {
    rc := http.NewResponseController(w)
    w.Header().Set("Content-Type", "text/event-stream")

    tick := time.NewTicker(15 * time.Second)
    defer tick.Stop()
    for {
        _ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
        if _, err := io.WriteString(w, ": heartbeat\n\n"); err != nil {
            return // the client is gone or too slow
        }
        if err := rc.Flush(); err != nil {
            return
        }
        select {
        case <-tick.C:
        case <-httpserver.Draining(r.Context()):
            _, _ = io.WriteString(w, "event: shutdown\ndata: reconnect\n\n")
            return
        case <-r.Context().Done():
            return
        }
    }
}
```

## End streams when the server shuts down

`http.Server.Shutdown` waits for active requests to finish, and a stream
never finishes by itself, so without help it holds shutdown until
`ShutdownTimeout` runs out and is then cut off mid-message. The request's
context is no help either: a `Group` keeps it alive during the drain on
purpose.

`Draining(r.Context())` returns a channel that closes as soon as the group
starts shutting down. Select on it next to `r.Context().Done()`, send a
last event (clients that support it reconnect elsewhere), and return. The
group then finishes shutting down without waiting for the timeout.

## Pass a context instead

When the stream is fed by something that takes a context (a subscription, a
query, a watch), derive one with `StreamContext`. It is canceled when
shutdown starts, so the feed ends without a `select` on `Draining`:

```go
ctx, cancel := httpserver.StreamContext(r.Context())
defer cancel()

for msg := range subscribe(ctx) { // closes its channel when ctx ends
    // write and flush msg
}
if errors.Is(context.Cause(ctx), httpserver.ErrDraining) {
    // the server is shutting down: send a last event
}
```

`r.Context()` itself stays alive during the drain, so ordinary handlers and
the work they do are not interrupted.

## Hijacked connections and WebSockets

`http.Server.Shutdown` does not track hijacked connections, which includes
WebSockets: once a handler hijacks the connection, the server neither waits
for it nor closes it, and `ShutdownTimeout` does not apply. The request
context is not canceled on hijack either. Select on `Draining` in the
connection's loop and close it yourself, or register a hook with
`srv.RegisterOnShutdown`, which `Shutdown` calls in its own goroutine as
shutdown begins, to close hijacked connections you track. The hook runs
for each server of the group, also when only one of them is shut down.

Outside a `Group` (a server run directly, or a handler under
`httptest`), `Draining` returns a nil channel, which never fires, and
`StreamContext` ends only with the request, so the same handler works
unchanged.
