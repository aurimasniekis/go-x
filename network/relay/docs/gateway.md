---
title: The gateway side
weight: 2
summary: "Accept relayed connections, check tokens, and serve TCP and DNS from them."
---

`relay.NewListener` takes over an ordinary `net.Listener` and a TLS server
configuration with a certificate. `Serve` accepts relays; `Service` returns a
`net.Listener` per kind of stream.

```go
l, err := relay.NewListener(inner, serverTLS,
    relay.WithAuthorizer(checkToken),
    relay.WithLogger(logger),
)
```

Call `Serve` and accept from both services. A stream that nobody accepts within
the handshake timeout is refused.

## Checking the token

There are two places, and they can be used together.

**`WithAuthorizer`** runs before `Accept` returns the stream. A stream it refuses
never reaches the application. It has 3 seconds per stream
(`WithAuthorizeTimeout`): its context then ends, and a later yes is refused.
Return when the context ends, or the stream keeps its place among the pending
ones. Use an authorizer always, if the token can be checked from the token, the
service and the address alone:

```go
func checkToken(ctx context.Context, token string, s relay.Service, local netip.AddrPort) error {
    _, err := leases.Check(ctx, token)
    return err
}
```

**After `Accept`**, when the server wants the identity anyway. The stream is not
accepted yet: the relay learns that with the first `Read`, `Write` or
`CloseWrite`. Look at `Token` first and `Close` a stream you do not want; the
relay then has sent nothing of the workload.

```go
stream := conn.(*relay.Conn)
identity, err := leases.Check(ctx, stream.Token())
if err != nil {
    return stream.Close()
}
```

The other side waits for that first call, so make it within the relay's
`HandshakeTimeout`. A server that dials somewhere before it reads or writes has
that dial inside the limit.

A server that wraps the listener, as `tls.NewListener` does, returns its own
connection type. Check the token below the wrapper.

## Ending a stream

`Close` ends the answer: the workload sees a clean end of what it got. When what
feeds the stream broke, call `Abort` instead, and the workload sees a reset.

## Addresses

`LocalAddr` is what the workload connected to, as the relay reports it, and is
usually the relay's own address: what tells connections apart is the port. Do
not use it as a destination to dial. The name the client wants is in its TLS
ClientHello or its `Host` header.

The listener trusts the address because it trusts the token. It cannot verify
it.

## DNS

A DNS stream is DNS over TCP, so any DNS server that serves a `net.Listener` can
take `l.Service(relay.DNS)`. Queries that came over UDP from all clients of one
relay share one stream and have identifiers chosen by the relay. Answer them in
any order.

## Stopping

Ending the context of `Serve` closes the listener and cuts connections that have
not reached `Accept`. Accepted connections stay open: they belong to the server
that accepted them, which shuts them down in its own way.
