# wsserver

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/wsserver.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/wsserver)

Guarded WebSocket endpoints for signed-in browsers: strict origin, single-use
tickets, connections that end with the session, keepalive, a bounded priority
send queue and draining.

It is for sockets that act for a signed-in user, such as a web terminal or a
live log view. It is not a WebSocket client, and it does not accept API
tokens. Framing and the close handshake come from
[coder/websocket](https://github.com/coder/websocket); none of its types is
exported.

## Install

```sh
go get github.com/aurimasniekis/go-x/wsserver@latest
```

## Usage

A browser cannot set headers on a WebSocket, so the page first asks a normal,
CSRF-protected route for a ticket and then offers it as a second subprotocol.

```go
tickets, err := wsserver.NewTickets()
if err != nil {
    return err
}
ws, err := wsserver.New("https://app.example.com", tickets)
if err != nil {
    return err
}

// POST, behind the session, origin and CSRF checks.
func ticket(w http.ResponseWriter, r *http.Request) {
    t, err := tickets.Issue(r.Context(), subject(r)) // user, session, resource
    if err != nil {
        http.Error(w, "no ticket", http.StatusServiceUnavailable)
        return
    }
    w.Header().Set("Cache-Control", "no-store")
    _ = json.NewEncoder(w).Encode(map[string]string{"ticket": t.Protocol.Reveal()})
}

// GET, behind the session check.
func socket(w http.ResponseWriter, r *http.Request) {
    watch := sessions.Watch(sess) // before Accept
    defer watch.Close()
    conn, err := ws.Accept(w, r, wsserver.Upgrade{
        Subject:   subject(r), // never from the client
        Protocols: []string{"terminal.v1"},
        Guard:     wsserver.Guard{Check: check, Signal: watch.C},
    })
    if err != nil {
        return // Accept has answered
    }
    defer conn.Close(wsserver.StatusNormal, "")
    for {
        _, data, err := conn.Read(r.Context())
        if err != nil {
            return
        }
        if err := conn.Send(r.Context(), wsserver.Bulk, wsserver.Binary, data); err != nil {
            return
        }
    }
}
```

In the page:

```js
const { ticket } = await fetchTicket(); // your CSRF-protected POST
const socket = new WebSocket(url, ["terminal.v1", ticket]);
```

The handler must not return while the socket is in use: the connection ends
with the request's context.

### At exit

`net/http` does not wait for WebSockets, so `httpserver.Group.Run` returns
while they are still closing. Wait for them:

```go
err := group.Run(ctx)
stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
defer cancel()
err = errors.Join(err, ws.Shutdown(stop))
```

## What it guarantees

- One public origin, compared by scheme, host and port.
- A ticket works once, for 30 seconds, for one user, session and resource. It
  is removed from the request and never logged.
- The connection ends when the session does, and drops what was still queued.
  A check that cannot run ends it too.
- 20 sockets per user and 1000 per process unless you say otherwise.
- `Control` messages pass queued `Bulk` ones; queues are bounded.
- `Close` and `Shutdown` return in bounded time, whatever the peer does.

Permissions are not checked for you: authorize the resource when you issue
the ticket, when you accept, and in the guard's check if it can be taken
away.

## Guides

- [Setting up](docs/setup.md): the two routes, middleware, the page and the
  reverse proxy.
- [Tickets](docs/tickets.md): what they are bound to, several processes,
  writing a store.
- [Sessions](docs/sessions.md): the guard with auth/session and auth/webapi,
  permission checks, close codes for pages.
- [Sending](docs/sending.md): priorities, queue bounds, terminals and log
  views.
- [Shutdown](docs/shutdown.md): draining and the time budget.
- [Threat model](docs/threat-model.md): what is defended, and what is not.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
