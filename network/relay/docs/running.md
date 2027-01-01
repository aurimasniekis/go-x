---
title: Running a relay
weight: 1
summary: "Where the relay listens, how it gets its token, what happens when the gateway is away."
---

The relay is one call to `relay.Run`, in a process the workload cannot control.
See [client.go](../client.go) for every field.

## Addresses

`Listen` is the relay's address on the workload's network. Run refuses an
unspecified address (`0.0.0.0` or `::`), so that the relay does not also accept
from the network that leads to the gateway.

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
| Gateway cut off in the middle of an answer | a reset, not an end |
| Stream idle for `IdleTimeout` | the connection is broken off |

The relay keeps no connection for TCP between workload connections, so there is
nothing to reconnect. The stream for DNS over UDP is opened with the next query.
A query that was on a stream when it broke is not sent again; DNS clients
repeat it.

## Wire format

One TLS 1.3 connection per stream. The relay sends one frame, the gateway one
reply byte, then both send plain bytes. The layout is in the package
documentation ([doc.go](../doc.go)). A DNS stream holds messages with two-byte
lengths, as DNS over TCP does.
