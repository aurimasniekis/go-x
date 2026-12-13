---
title: Slow clients
weight: 40
summary: "Cut off clients that stop reading a response or stop sending a body, without limiting slow clients that keep moving."
---

`http.Server` timeouts are totals: `WriteTimeout` ends a long download
or event stream, and without it a client that stops reading holds a
goroutine and the response in memory for as long as it keeps the
connection open. `WriteProgress` and `ReadProgress` bound *progress*
instead: each write or read must complete within an idle time, however
long the whole transfer takes.

```go
handler := httpmw.Chain(
    httpmw.ReadProgress(httpmw.WithReadIdle(15*time.Second)),
    httpmw.WriteProgress(httpmw.WithWriteIdle(30*time.Second)),
    httpmw.LimitBody(1<<20, nil),
)(mux)
```

Both work through [`http.ResponseController`](https://pkg.go.dev/net/http#ResponseController)
deadlines, so they need a real server connection (HTTP/1 or HTTP/2 from
`net/http`); on a recorder or any writer without deadline support they do
nothing. Do not combine them with `http.Server.WriteTimeout` or
`ReadTimeout` on the same routes: those would still cap the total.

## Writes

`WriteProgress` splits each `Write` into pieces of at most 32 KiB
(`WithWriteChunk`) and, before each piece and each `Flush`, sets the write
deadline to now plus the idle time (`WithWriteIdle`, default 30 s). A
stalled client makes the write fail with a timeout (`errors.Is(err,
os.ErrDeadlineExceeded)`); the handler should return, and the server closes
the connection. After the handler returns, net/http's final flush gets one
more idle period (unless the handler hijacked the connection: then no
deadline is set). `WriteProgress` also clears the write deadline that the
server's `WriteTimeout` set, so it replaces that timeout for the request:
total response time is bounded by progress only. A deadline an earlier request left on a keep-alive
connection is cleared first.

Event streams that stay silent for longer than the idle time are fine as
long as nothing is being written: the deadline only matters while a write
is in progress. Send a comment line periodically if a proxy needs traffic.

### WebSockets

Nothing is exempt by default: a client can add upgrade headers to any
`GET`, so an automatic exemption would let it switch the guard off on a
download. A handler that hijacks the connection is released anyway: `Hijack`
clears the write deadline and none is set after the handler returns. To
pass the real WebSocket handshake (a body-less HTTP/1.1 `GET` with
`Connection: upgrade` and `Upgrade: websocket`) through untouched on
chosen routes, list them with `WithWriteWebSocketPaths("/ws")`.

## Reads

`ReadProgress` replaces the request body with one that sets the read
deadline to now plus the idle time (`WithReadIdle`, default 30 s) before
every read. A client that declares a body and then sends nothing fails the
handler's read with a timeout. At the end of the body the deadline is
cleared, so a handler that goes on to stream a response is unaffected.
Requests without a body are not touched.

An upload that keeps moving can still last forever. Bound it in either of
two ways:

- the handler sets its own deadline for the route with
  `http.NewResponseController(w).SetReadDeadline(...)`; every read then
  waits for the sooner of the idle deadline and that one, and a zero time
  removes the bound;
- or set a default for all handlers with `WithBodyBound(5*time.Second)`,
  counted from the first read.

### Unread bodies

When a handler answers without reading the body (a 401, a 404, a 413),
net/http would try to drain up to 256 KiB of it, with no deadline. Over
HTTP/1 the guard sets `Connection: close` before the final header is
written and sets the read deadline to now when the handler returns, so
neither drain waits and the connection is closed. HTTP/2 needs neither and
only gets the per-read deadlines.

## Testing

Both middleware take a clock (`WithWriteClock`, `WithReadClock`), so tests
can check which deadline each piece got without waiting. A
`ResponseWriter` that records `SetWriteDeadline` and `SetReadDeadline`
calls is enough; for an end-to-end check serve the handler over
`net.Pipe` connections, where a client that does not read blocks the
server's writes exactly like a full socket buffer.
