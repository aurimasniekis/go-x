---
title: Serving
weight: 2
summary: "Sockets, limits, observing, and what the server does not cover."
---

`ServePacket` serves a `net.PacketConn` and `Serve` a `net.Listener`. Both run
until their context ends or the socket fails, then close it. One `Server` can
serve any number of them.

## Sockets

- Bind one socket per address. A UDP socket on an unspecified address gives the
  handler no arrival address, and on a host with several addresses it may answer
  from another one than the client asked.
- Serve TCP on the same address and port as UDP, for truncated answers.
- UDP responses have at most 512 bytes, or what the client announces with EDNS
  up to 1232. A larger one is sent without records and marked truncated.
- A TCP response has at most 65535 bytes. An answer with more addresses than
  fit is `SERVFAIL`.
- Queries over 1232 bytes are not read.

A stream does not have to be a TCP socket: any `net.Listener` works. Something
that carries the datagrams of a UDP client over such a stream receives complete
responses, and has to shorten them for its client itself.

## Limits

Each call of `ServePacket` or `Serve` has its own limits. They are shared by all
clients of that socket, so one busy client can use up another's share: give
clients that must not affect each other their own sockets.

| Option | Default | Over the limit |
| ------ | ------- | -------------- |
| `WithRateLimit` | 500 per second, bursts of 1000 | UDP: dropped. TCP: `REFUSED` |
| `WithConcurrency` | 128 queries with the handler | UDP: dropped. TCP: `REFUSED` |
| `WithMaxConns` | 128 connections | closed at once |
| `WithIdleTimeout` | 30 seconds | connection closed |
| `WithTimeout` | 5 seconds | the handler's context ends |

The rate limit also counts messages that get an error response. Messages that
are dropped without one (shorter than a header, over 1232 bytes, or
responses) do not count.

A UDP source address can be forged. A server that others can reach may be used
to send responses to a victim, up to the rate limit; do not expose it to an
open network.

## Observing

```go
dns.WithObserver(func(e dns.Event) {
    queries.WithLabelValues(string(e.Outcome)).Inc()
})
```

The function is called for every message and for every connection turned away,
from several goroutines, sometimes from the one that reads the socket: keep it
quick. `Event.Query.Name` is empty when the name was not valid. Names come from
clients, so do not use them as metric labels.

## Not covered

- Forwarding and caching: the server never looks anything up.
- Records other than `A` and `AAAA`, zone transfers, dynamic updates, DNSSEC.
- DNS over TLS or HTTPS. A TLS listener passed to `Serve` carries the same
  framing, but that combination is not tested.
