---
title: Sessions
weight: 30
summary: "Ending sockets with the session: auth/session, auth/webapi with EndWithSession and ContextGuard, permission checks and close codes."
---

Every socket has a `Guard`. The zero guard is refused.

## With auth/session

```go
s, _ := session.FromContext(r.Context()) // set by the session middleware
token, _ := cookie.Value(r)

watch := manager.Watch(s) // before Accept, so no sign-out is missed
defer watch.Close()

conn, err := ws.Accept(w, r, wsserver.Upgrade{
    Subject:   wsserver.Subject{UserID: s.UserID, SessionID: s.ID, Resource: "terminal:42"},
    Protocols: []string{"terminal.v1"},
    Guard: wsserver.Guard{
        Signal: watch.C,
        Check: func(ctx context.Context) error {
            _, err := manager.Validate(ctx, token)
            return err
        },
    },
})
if err != nil {
    return // Accept has answered
}
defer conn.Close(wsserver.StatusNormal, "") // runs before watch.Close
serve(r.Context(), conn)
```

- Use `Validate`, not `Authenticate`: an open socket must not keep its session
  alive.
- Give the manager `session.WithRevocations`, so that a sign-out ends the
  socket at once. Without it, and for sign-outs handled by another process,
  the check every minute (`Guard.Every`) finds it.
- A rotated session (new password, step-up) ends the socket. The page
  reconnects with its new cookie and a new ticket.

## With auth/webapi

`API.EndWithSession` already watches the session and cancels the request's
context. `ContextGuard` turns that into the end of the socket:

```go
mux.Handle("GET /terminal/{id}/socket",
    api.Browser()(api.RequireAuth(api.EndWithSession()(http.HandlerFunc(
        func(w http.ResponseWriter, r *http.Request) {
            p, _ := webapi.PrincipalFrom(r.Context())
            conn, err := ws.Accept(w, r, wsserver.Upgrade{
                Subject: wsserver.Subject{
                    UserID:    p.UserID,
                    SessionID: p.SessionID, // empty for an API token: refused
                    Resource:  "terminal:" + r.PathValue("id"),
                },
                Protocols: []string{"terminal.v1"},
                Guard:     wsserver.ContextGuard(),
            })
            if err != nil {
                return
            }
            defer conn.Close(wsserver.StatusNormal, "")
            serve(r.Context(), conn)
        })))))
```

`EndWithSession` also ends the request when its check fails, so such a socket
reports "session ended" for a failing store too.

`ContextGuard` alone relies on such middleware: if nothing cancels the
request's context at sign-out, nothing ends the socket. `Signal` and `Every`
only say when to run `Check`, so setting one without `Check` is refused.

## Permissions

A session check says nothing about what the user may still do. If access to
the resource can be taken away while a socket is open, check it too. Return
`ErrSessionEnded` to end the socket as signed out, or any other error to end
it as "check failed":

```go
guard := wsserver.ContextGuard()
guard.Every = 30 * time.Second
guard.Check = func(ctx context.Context) error {
    ok, err := permitted(ctx, userID, resource)
    if err != nil {
        return err
    }
    if !ok {
        return wsserver.ErrSessionEnded
    }
    return nil
}
```

## Close codes for pages

| Cause | Code | Reason | Queued messages |
| ----- | ---- | ------ | --------------- |
| `Close(code, reason)` | as given | as given | sent |
| `ErrDraining` | 1001 | | sent |
| handler returned (`ErrClosed`) | 1001 | | dropped |
| `ErrSessionEnded` | 1008 | session ended | dropped |
| `ErrGuardFailed` | 1011 | check failed | dropped |
| `ErrMessageTooBig` | 1009 | chosen by the library | dropped |
| `ErrPingTimeout`, `ErrWriteTimeout` | none: cut | | dropped |

`WithCloseStatus` replaces the code and reason for the first five causes
after `Close`, for example 4401 for `ErrSessionEnded`.

`Close` and draining send the queue first. The guard is still watched while
they do: a sign-out or a failed check drops what is left, and the close code
and `Err` stay those of `Close` or the drain.

That holds only while the handler stays. When it returns, its deferred
`watch.Close` runs and the request's context ends, so neither can report a
sign-out any more. Call `conn.Close` before the handler returns, also when the
connection is draining: it waits until the connection is closed. With
`defer`, register it after `watch.Close`, so that it runs first.

A check that takes longer than 10 seconds counts as failed. Make it return
when its context ends: a connection keeps its place in the limits until it
does.

A check that panics after the upgrade ends its socket as "check failed"; the
panic is logged with its stack and the type of its value. A panic in the
first check, inside `Accept`, reaches the HTTP server as any handler's does.
