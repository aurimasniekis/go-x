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
- Behind address translation the server does not see the address the client
  asked; see the `Arrival` section of [answering queries](answers.md).

A stream does not have to be a TCP socket: any `net.Listener` works. Something
that carries the datagrams of a UDP client over such a stream receives complete
responses, and has to shorten them for its client itself.

## Limits

Each call of `ServePacket` or `Serve` has its own limits. They are shared by all
clients of that socket, so one busy client can use up another's share: give
clients that must not affect each other their own sockets.

| Option | Default | Over the limit |
| ------ | ------- | -------------- |
| `WithRateLimit` | 500 per second, bursts of 1000 | UDP: dropped. TCP: the connection is not read until there is room |
| `WithConcurrency` | 128 queries being handled | UDP: dropped. TCP: `REFUSED` |
| `WithMaxConns` | 128 connections | closed at once |
| `WithIdleTimeout` | 30 seconds | connection closed |
| `WithWriteTimeout` | 2 seconds to take a response | connection closed |
| `WithTimeout` | 5 seconds | the handler's context ends, `SERVFAIL` |

A connection that has waited for the rate limit as long as the idle timeout is
closed. Each connection also has at most 32 queries whose responses are not
written yet; it is not read until one is. A client that does not read its
responses therefore holds up only its own connection: a TCP query leaves the
concurrency limit when the handler returns, before the response is written.

A UDP query stays in the concurrency limit until its response is written and
the observer has returned. A socket or observer that stalls therefore fills the
limit, and further UDP queries are dropped instead of piling up.

A query still waiting for the rate limit when serving ends is not reported to
the observer.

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
quick, and let it return rather than call `runtime.Goexit`.

Events are not rate limited: dropped and limited messages are reported too, so
a flood of them is a flood of calls. An observer that writes an audit record or
a log line for each lets any client fill it and slow the socket; sample or
count those.

`Event.Query.Name` is empty when the name was not valid. Otherwise it is up to
253 bytes that the client chose. Do not use it as a metric label, and note that
sending names to a log outside your network is a way for a client to send data
there.

## Not covered

- Forwarding: the server never looks anything up by itself. The
  [forwarder](forwarding.md) is for the program's own lookups.
- Records other than `A` and `AAAA`, zone transfers, dynamic updates, DNSSEC.
- DNS over TLS or HTTPS. A TLS listener passed to `Serve` carries the same
  framing, but that combination is not tested.
