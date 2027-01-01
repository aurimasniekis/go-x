---
title: Running a relay
weight: 1
summary: "Where the relay listens, how it gets its token, what happens when the gateway is away."
---

The relay is one call to `relay.Run`, in a process the workload cannot control.
See [client.go](../client.go) for every field.

## Addresses

`Listen` is the relay's address on the workload's network. Run refuses an
unspecified address (`0.0.0.0` or `::`).

An address alone does not keep other networks out: Linux accepts a packet for
any of its addresses on any interface, and answers a forged source wherever the
routes lead. So Run confines itself to the interface that holds `Listen`:

- The default sockets are bound to it (`SO_BINDTODEVICE`). Linux 5.7 and later
  allow that to an unprivileged process; older kernels need `CAP_NET_RAW`.
- Connections and datagrams whose source is outside the network of `Listen` on
  that interface are dropped. For workloads behind a router, list their
  networks in `Sources`. A `/32` address on the interface needs that too.

Run does not start if no interface, or more than one, holds the address, or if
a socket cannot be bound. For a link-local address, give the interface as the
zone (`fe80::1%eth0`).

### When the interface is recreated

A socket is bound to one interface, not to its name. If that interface is
removed and made again, as by `docker network disconnect` and `connect`, the old
sockets receive nothing more. Run looks every 5 seconds and returns an error
wrapping `ErrInterfaceLost`: let a supervisor start the relay again. A changed
address, a renamed interface or a link that went down does not end Run.

### Your own listeners

`ListenStream` and `ListenPacket` replace the default sockets, and with them the
binding. A replacement has to accept only what arrived on the workload's
interface and send nothing by another one; the relay cannot check that. The
source check still applies, so `Listen` must be on an interface and the
connections must report IP addresses. On systems other than Linux both are
required (`ListenPacket` only with `DNS`).

`Ports` are the TCP ports the workload can connect to; there is no "any port".
With `DNS`, port 53 is added over TCP and UDP. Listening on ports below 1024
needs the right to do so in the relay's environment.

The relay decides nothing about names. Point the workload's resolver at
`Listen`, and let the DNS server behind the gateway answer with addresses that
lead back to the relay.

The relay does not forward packets: keep IP forwarding off in its container,
and give the workload's network no other way out. The module cannot check that.

## Token

`Token` is called for every stream, so a renewed token is used without a
restart. It runs under `HandshakeTimeout`. Its error is not logged, because such
errors tend to quote the secret; log it inside the function if you need it.

A token proves who the relay is, and with it the gateway believes the relay
about the address of each connection. Give the relay the token, never the
workload.

## Opening streams

At most `MaxOpening` streams are being opened at once; further connections wait
for a turn, for at most half of `HandshakeTimeout`, and are then reset. A stream
that is started so has at least the other half to be accepted in, which is longer
than the gateway gives its authorizer by default. Raise `MaxOpening` if one
workload opens many connections in bursts and the gateway has room.

The stream for DNS over UDP is replaced after `DNSStreamAge`, so that it gets a
new token. Answers still due on the old one are delivered, or become SERVFAIL
after `HandshakeTimeout`. If the gateway refuses the new stream, answers stop.

## TLS

`TLS` needs what verifies the gateway, usually `RootCAs`. The name to verify is
the host of `Gateway` unless `ServerName` is set. TLS 1.3 is enforced and
`InsecureSkipVerify` is refused.

## When something fails

| What | What the workload sees |
| --- | --- |
| Gateway unreachable, wrong certificate, token refused | the connection is closed or reset, nothing was sent on |
| DNS query with no way to the gateway | SERVFAIL |
| Gateway restarts | new connections work once it is back |
| The relay's interface is recreated | Run returns within 5 seconds, for a restart |
| Gateway cut off in the middle of an answer | a reset, not an end |
| Stream idle for `IdleTimeout` | the connection is broken off |
| Gateway calls `Abort` | a reset |
| Connection from outside the workload's network | a reset; datagrams get no answer |

Warnings that repeat, which a workload can cause at will, are written once a
minute with a count.

## Testing the isolation

An opt-in test runs the relay on two Docker networks and tries a forged source
and a connection from outside, each first against unprotected sockets. It also
recreates the relay's interface and expects Run to end:

```sh
go test -tags integration -run TestIntegration ./...
```

The relay keeps no connection for TCP between workload connections, so there is
nothing to reconnect. The stream for DNS over UDP is opened with the next query.
A query that was on a stream when it broke is not sent again; DNS clients
repeat it.

## Wire format

One TLS 1.3 connection per stream. The relay sends one frame, the gateway one
reply byte, then both send plain bytes. The layout is in the package
documentation ([doc.go](../doc.go)). A DNS stream holds messages with two-byte
lengths, as DNS over TCP does.
