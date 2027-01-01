---
title: Answering queries
weight: 1
summary: "Handlers, which names reach them, record types, and what a failure becomes."
---

A `Handler` gets a `Query` and returns an `Answer`. It is called once per
acceptable question, from many goroutines at once.

## What reaches the handler

`Query.Name` is in lower case ASCII without the trailing dot. Only names of two
or more labels made of letters, digits, `-` and `_` arrive. The server itself
refuses (`REFUSED`):

- names with any other byte, including everything that is not ASCII
  (internationalised names arrive in their `xn--` form, as clients send them);
- single-label names, such as `localhost`;
- reverse lookups below `in-addr.arpa` and `ip6.arpa`;
- classes other than `IN`.

Give clients no search domain: a search turns one lookup into several, and a
handler that accepts every name also accepts `api.example.com.corp.example`.

`Query.Local` is the local address of the socket or connection. It identifies
the asker only if each client has its own and no other client can reach it.
`Query.Remote` is the other end, which may be the address of a proxy or of a
NAT rather than of the client.

## The answer

| `Answer.Kind` | Response |
| ------------- | -------- |
| `NameError` (the zero value) | `NXDOMAIN` |
| `NoData` | the name exists, no records |
| `Addresses` | `A` or `AAAA` records from `Addrs` |

An `A` question gets the IPv4 addresses, an `AAAA` question the IPv6 ones. Every
other type of an existing name has no data, including `HTTPS` and `SVCB`: those
records would point clients at HTTP/3 and encrypted ClientHello keys. `TXT`,
`MX` and `SRV` have no data too, so software that finds its servers through
them does not work against this server.

`Answer.TTL` is 5 seconds unless set. Negative answers have no `SOA` record, so
resolvers have nothing to cache them by.

## Failures

An error, a panic or an unknown `Kind` becomes `SERVFAIL`, and the cause is in
`Event.Err`. Only an observer sees that cause: without one a panic leaves no
trace. `Event.Err` has the panic value but no stack, so recover and log in the
handler if you need it.

The context ends after `WithTimeout` (5 seconds by default), and an answer that
comes after that is not given out: it is `SERVFAIL` too. The server does not
abandon a handler that ignores its context: the query keeps its place in the
concurrency limit until the handler returns.

## Looking names up

No handler looks names up unless you make it. A `Forwarder` is a `Handler` that
refuses every name by default; see [forwarding](forwarding.md).

## Arrival

`Arrival(allow)` answers each allowed name with `Query.Local`, so a client
connects back to the gateway it asked. `allow` decides names; `nil` allows all.

- The socket must have a specific address. On `:53` the server cannot tell
  where a UDP query was sent, and `Arrival` answers `SERVFAIL`.
- The answer has the family of the socket: over IPv4 there is no `AAAA` data.
  A client that needs both needs a handler that knows both addresses.

### Behind address translation

Behind a published container port, a Kubernetes Service or any other
destination NAT, the server sees its own address *after* the translation.
`Arrival` would answer with that address, which is not the one the client asked
and which it may not reach. Answer with a configured address instead:

```go
public := netip.MustParseAddr("192.0.2.10")
handler := dns.HandlerFunc(func(ctx context.Context, q dns.Query) (dns.Answer, error) {
    if !allowed(q.Name) {
        return dns.Answer{Kind: dns.NameError}, nil
    }

    return dns.Answer{Kind: dns.Addresses, Addrs: []netip.Addr{public}}, nil
})
```

## Zone

`Zone(records, next)` answers the listed names and passes the others to `next`;
without one they do not exist. `*.svc.internal` matches exactly one label:
`a.svc.internal`, not `svc.internal` or `a.b.svc.internal`. An exact name wins.

A name above a listed one, such as `svc.internal` here, exists: if `next` does
not have it either, it gets no data rather than `NXDOMAIN`, which some
resolvers take to mean that nothing exists below it.

`Zone` panics on a name the server would never pass to it. Check a table from a
configuration file with `CheckZone` first.

```go
if err := dns.CheckZone(records); err != nil {
    return err
}

handler := dns.Zone(records, dns.Arrival(allow))
```
