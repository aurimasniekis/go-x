---
title: Running the gateway
weight: 1
summary: Server settings, client identities, certificates, upstream addresses and shutdown.
---

## Serve it

A [Gateway](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Gateway)
is the whole handler of an `http.Server`. Do not put a router such as
`http.ServeMux` in front: it rewrites paths and does not route `CONNECT`.

The server's own limits are yours to set. They are what protects the gateway
from clients that connect and send slowly:

| Setting | Why |
| ------- | --- |
| `ReadHeaderTimeout` | a client that never finishes its headers |
| `IdleTimeout` | idle keep-alive connections |
| `MaxHeaderBytes` | header memory; 64 KiB is applied inside inspected connections |

`ReadTimeout` and `WriteTimeout` end long downloads and uploads, so leave them
unset unless every request is short.

Inside an inspected connection the TLS handshake and the headers of each
HTTP/1.1 request are bounded by `WithReadHeaderTimeout` (30 seconds). It does
not bound HTTP/2 headers: there the idle timeout (`WithIdleTimeout`, one hour)
closes a connection that stops in the middle of them.

The gateway limits open flows per identity (`WithMaxFlows`, 128) and in total
(`WithMaxTotalFlows`, 4096). It does not limit the connections or
authentication attempts of the proxy: the `http.Server` and its listener do.
Transparent connections that are not identified yet are limited by
`WithMaxAuthenticating` (256).

A refused request whose body is not finished is answered after 5 seconds (or a
shorter `WithReadHeaderTimeout`), and its connection is closed.

A client's credential crosses the network to the gateway with every
connection. Serve the proxy on a network only the client can reach, or over TLS
(`ServeTLS` with HTTP/1.1: `CONNECT` over HTTP/2 is refused).

## Identify clients

An [Authenticator](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Authenticator)
turns a request into an `Identity`. Use something the client cannot choose: a
secret in `Proxy-Authorization`, checked against your lease or token store, or
the listener the request arrived on (one listener per client, read from the
request context with `http.Server.ConnContext`).

```go
auth := gateway.AuthenticatorFunc(func(ctx context.Context, r *http.Request) (gateway.Identity, error) {
    id, ok := r.Context().Value(listenerKey{}).(gateway.Identity)
    if !ok {
        return gateway.Identity{}, errors.New("unknown listener")
    }
    return id, nil
})
```

Every client that can use a listener gets the identity bound to it.

## Certificates

Inspection needs certificates that clients trust. The gateway asks a
[Certificates](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Certificates)
implementation for one per inspected connection, with the client's tenant and
the normalized host. Keep the issued certificates in a bounded cache and make
them short-lived. Give clients only the CA certificate: whoever holds its key
can impersonate any site to them.

A client that pins its server's certificate cannot be inspected. It needs a
tunnel (see [Decisions](decisions.md)), which carries no credential.

## Reach upstreams

The gateway resolves names itself, as fully qualified names, and checks every
address it connects to with `netpolicy`: loopback, private, link-local and
cloud metadata addresses are refused. `WithNetPolicy` opens single internal
destinations and adds private certificate authorities. Upstream certificates
are always verified; there is no option to skip it. No HTTP proxy from the
environment is used.

```go
gateway.WithNetPolicy(netpolicy.Policy{
    AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("10.0.5.20/32")},
    ExtraRoots:    []*x509.Certificate{internalCA},
})
```

## Keep clients from reaching the gateway through it

A client that reaches the gateway through itself arrives from the gateway's
address and could be taken for another client. So the gateway refuses to dial
where it is served, with `address_blocked`, even where `WithNetPolicy` allows
the address. Call `Serving` for **every** listener before it accepts:

```go
listener, err := net.Listen("tcp", ":3128")
if err != nil {
    return err
}
g.Serving(listener.Addr())
return server.Serve(listener)
```

List other ways back with `WithRefusedAddresses`: a load balancer in front,
another instance, a forwarded port.

As a fallback the gateway also learns the port of every request's connection
and refuses it on every address of this machine. Do not rely on that: a
listener without a request yet is unknown, and behind a PROXY protocol listener
the local address is the load balancer's, so the gateway's own port is never
learned.
An address that leads here in a way the gateway cannot see, such as address
translation, is only refused when it is listed.

## Keep clients from going around it

The gateway controls only what is sent through it. Whatever runs the clients
must leave them no other route: no direct network access and no DNS.

## Shut down

`http.Server.Shutdown` does not see tunnels and inspected connections. Call
both, and give them a deadline: a tunnel or upgraded connection ends only when
its two sides do. `Gateway.Shutdown` also closes the listeners of
`ServeTransparent`.

```go
ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
defer cancel()
var wg sync.WaitGroup
wg.Go(func() { _ = server.Shutdown(ctx) })
wg.Go(func() { _ = g.Shutdown(ctx) }) // cuts what is left at the deadline
wg.Wait()
```
