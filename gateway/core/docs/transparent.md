---
title: Transparent access
weight: 4
summary: Serve programs that know of no proxy, with network/dns and network/relay, CA certificates, forwarded ports and WebSocket.
---

A program on an isolated network opens `https://api.example.com/` as it always
does. No proxy variable is set; the gateway takes the connection, reads the
name from it and judges it like a proxy request.

```text
program ── "https://api.example.com/v1"
  1 DNS: api.example.com?  -> relay -> network/dns: allowed name? the address asked
  2 TCP to that address, port 443  -> relay
  3 TLS 1.3 with a token           -> gateway: identity from the token
  4 ClientHello: read, not answered. The name is the SNI
  5 decide the connection (protocol "connect")
  6 certificate for the name, finish TLS
  7 per request: Host equals SNI, decide, attach credentials
  8 the gateway resolves the name itself, checks the address, verifies TLS
```

Only steps 1 to 4 differ from the explicit proxy. A Decider sees the same
[Operation](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Operation)
either way, with `Entry` telling them apart.

## Serve the connections

[ServeTransparent](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Gateway.ServeTransparent)
takes any `net.Listener`. It needs a
[ConnAuthenticator](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#ConnAuthenticator),
which says who a connection belongs to from where it arrived, without reading
from it. There are no proxy credentials: without a ConnAuthenticator every
connection is closed.

```go
g, err := gateway.New(
    gateway.WithConnAuthenticator(authenticator),
    gateway.WithDecider(decider),
    gateway.WithCertificates(certificates),
)
if err != nil {
    return err
}
err = g.ServeTransparent(ctx, listener, gateway.Transparent{
    // nil Services: 443 is TLS, 80 is HTTP.
    Forwards: map[uint16]string{5432: "db.example.com:5432"},
})
```

The destination is the name the client sent and the **local port** of the
connection. A port serves what it is configured for, TLS or plain HTTP, and
nothing is guessed; a connection to another port is closed. The address the
client connected to is not used.

`ServeTransparent` returns when `ctx` ends, which cuts its connections, or
when the listener is closed. For a graceful stop call `Shutdown` first: it
closes the listeners and waits for the flows.

## Behind network/relay and network/dns

[network/relay](../../../network/relay) carries the connections of an isolated
network to the gateway and keeps the port each was opened to.
[network/dns](../../../network/dns) answers the names the workload may use with
the address it asked, which is the relay's. The gateway module imports neither.

```go
relays, err := relay.NewListener(inner, relayTLS,
    relay.WithAuthorizer(func(ctx context.Context, token string, _ relay.Service, _ netip.AddrPort) error {
        _, err := leases.Check(ctx, token)
        return err
    }))
if err != nil {
    return err
}

// Who is behind a stream: the token the relay sent with it.
authenticator := gateway.ConnAuthenticatorFunc(
    func(ctx context.Context, c net.Conn) (gateway.Identity, error) {
        stream, ok := c.(*relay.Conn)
        if !ok {
            return gateway.Identity{}, errors.New("not a relayed connection")
        }
        lease, err := leases.Check(ctx, stream.Token())
        if err != nil {
            return gateway.Identity{}, err
        }
        return gateway.Identity{ID: lease.ID, ExpiresAt: lease.ExpiresAt}, nil
    })

// g is built with gateway.WithConnAuthenticator(authenticator).

names, err := dns.NewServer(dns.Arrival(func(ctx context.Context, q dns.Query) (bool, error) {
    // Resolving a name grants nothing: the connection is decided again.
    return allowedName(ctx, q.Name)
}))
if err != nil {
    return err
}

errs := make(chan error, 3)
go func() { errs <- names.Serve(ctx, relays.Service(relay.DNS)) }()
go func() { errs <- g.ServeTransparent(ctx, relays.Service(relay.TCP), gateway.Transparent{}) }()
go func() { errs <- relays.Serve(ctx) }()
```

Next to the workload, `relay.Run` listens on ports 80 and 443, and on 53 with
`DNS: true`.

- `allowedName` is given no identity. For name rules that differ between
  workloads, ask who holds the stream's token on each query, as
  [workload/core](../../../workload/core/docs/access.md)
  shows under "The gateway's side".
- The DNS answers reach the workload only; the gateway looks every name up
  with its own resolver (`WithResolver`) and checks the address
  (`WithNetPolicy`). What the workload was told, or wrote into its
  `/etc/hosts`, only changes which name it asks for.
- Do not answer HTTPS or SVCB records, which announce HTTP/3 and encrypted
  ClientHello keys. network/dns has neither.
- A connection the gateway cuts is aborted, so the workload sees a reset and
  does not take what it got for complete.
- The gateway refuses to dial the address of its listeners. It does not know
  the relay's address on the workload's network: if the gateway can reach it,
  name it with `WithRefusedAddresses`.

Without a relay, listen on the gateway's own ports 443 and 80 and identify
connections by the listener or the peer address. The identity is only as good
as the network that keeps others from that listener.

## Certificates

An inspected TLS connection is decided before a certificate is asked for.
[pki/ca](../../../pki/ca) issues them; a `*ca.Manager` has the method
`Certificates` needs, with the tenant as the trust domain. The workload has to
trust that authority, and some programs cannot be made to: see
[limits](limits.md).

## Forwarded ports

A protocol that is not TLS or HTTP, such as a database or SSH, gets a port with
one fixed destination in `Forwards`. It is decided like a `CONNECT`
(`Entry` "forward") and is an opaque tunnel or nothing: it needs
`Verdict.Passthrough`, no credential, no body limit, and under the default
`TLSRequired` mode a tunnel exception. An address as destination needs
`WithIPLiterals`.

## Connections that are not identified yet

A connection is not a flow until the ConnAuthenticator has answered, so no flow
limit counts it. At most `WithMaxAuthenticating` (256) connections are being
authenticated at once, over all transparent listeners; one more is closed. A
call is given up on after `WithDecideTimeout`, and `Shutdown` ends its context
as soon as it starts. An authenticator that ignores its context keeps its place,
and holds up `Shutdown`, for as long as it runs. Whoever can reach the listener
can take all the places, so keep others away from it.

## WebSocket

A WebSocket upgrade, proxied or transparent, is decided once with
`Protocol` "websocket" and the method, path and query of the request. It needs
`Verdict.Upgrade` besides `Allow`; without it the upgrade is refused with
"upgrade_unsupported" (501):

```go
case op.Protocol == gateway.ProtocolWebSocket && op.Path == "/events":
    return gateway.Verdict{Allow: true, Upgrade: true}, nil
```

Credentials are attached to the upgrade request. After the upstream switches,
bytes are copied: **messages are not inspected**. The flow is decided again and
cut like any other, and closed after the idle timeout.

A route table does not name WebSocket operations. A verdict with a `MaxBody`
refuses the upgrade, since the limit could not be carried out. A re-decision
without `Upgrade`, or with a `MaxBody`, cuts the open connection. Only HTTP/1.1
upgrades are carried: HTTP/2 clients are not offered WebSocket.

## Refusals

A TLS connection that is refused gets a TLS `access_denied` alert and is
closed; a plain HTTP request gets the usual JSON answer. The
[observer](decisions.md) is told the code. It is also in the audit event of a
client that was identified, except for `too_many_flows`, which could flood the
log:

| Code | Why |
| ---- | --- |
| `unauthenticated` | the ConnAuthenticator did not accept the connection |
| `too_many_flows` | a flow limit, or too many connections being authenticated |
| `shutting_down` | `Shutdown` started before the client was served |
| `internal_error` | a panic or `runtime.Goexit` in the application's code ended the connection |
| `no_service` | nothing is configured for the port |
| `bad_client_hello` | not TLS, too large (64 KiB), or not complete in time |
| `no_server_name` | the ClientHello has no SNI |
| `encrypted_client_hello` | a tunnel was asked for and the name may be hidden |
