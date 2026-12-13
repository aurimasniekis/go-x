---
title: Client addresses
weight: 20
summary: "How Resolver finds the client IP behind reverse proxies and Cloudflare, why it walks X-Forwarded-For from the right, and how to configure trusted networks."
---

Behind a reverse proxy, the TCP peer of every request is the proxy. The
proxy reports the real client in `X-Forwarded-For`, but a client can send
that header too, with any address in it. `Resolver` takes the header into
account only as far as it was written by proxies you trust.

## Configuration

List the networks your proxies connect from, and nothing else:

```go
trusted, err := httpmw.ParsePrefixes(strings.Split(cfg.TrustedProxies, ",")...)
if err != nil {
    return fmt.Errorf("TRUSTED_PROXIES: %w", err)
}
resolver := httpmw.Resolver{Trusted: trusted}
```

`ParsePrefixes` accepts CIDR prefixes and single addresses, trims spaces
and skips empty entries. Examples:

| Deployment | `Trusted` |
| ---------- | --------- |
| No proxy, server faces the internet | empty (the zero `Resolver`) |
| Proxy on the same host | `127.0.0.1/32`, `::1/128` |
| Load balancer in a private subnet | that subnet, e.g. `10.0.4.0/24` |
| Kubernetes ingress | the pod network of the ingress controller |

Never list a network that untrusted clients can connect from: every
address in it may forge the header.

## The walk

`Resolve` starts at the TCP peer. While the current hop is trusted, it
moves one `X-Forwarded-For` entry to the left. The first untrusted hop is
the client. With `Trusted: 10.0.0.0/8`:

| Peer | `X-Forwarded-For` | Result | Why |
| ---- | ----------------- | ------ | --- |
| `198.51.100.9` | `192.0.2.66` | `198.51.100.9` | Peer is not a proxy; the header is ignored. |
| `10.0.0.5` | `203.0.113.7` | `203.0.113.7` | The proxy reports the client. |
| `10.0.0.5` | `192.0.2.66, 203.0.113.7` | `203.0.113.7` | The client sent `192.0.2.66`; the proxy appended the real address. |
| `10.0.0.5` | `203.0.113.7, 10.0.0.3` | `203.0.113.7` | Two proxies; both trusted hops are skipped. |
| `10.0.0.5` | `10.0.0.3, 10.0.0.2` | `10.0.0.3` | Every hop is trusted: the left-most is the best answer. |
| `10.0.0.5` | `203.0.113.7, unknown` | `10.0.0.5` | A malformed entry ends the walk at the last valid hop. |

Taking the left-most entry instead, as some code does, lets any client
choose its own address. Several `X-Forwarded-For` lines are read in order
as one list, so a proxy that adds a line of its own instead of extending
the first cannot be skipped.

Entries may carry a port (`203.0.113.7:4711`, `[2001:db8::7]:443`) or
brackets. IPv4-mapped IPv6 addresses are converted to IPv4 before they are
matched or returned, and zones are dropped. The RFC 7239 `Forwarded`
header is not read.

## Cloudflare

Cloudflare connects from its edge networks and sets `CF-Connecting-IP` to
the client address on every request. List the edge networks (published at
<https://www.cloudflare.com/ips/>, and changing from time to time, so load
them from configuration) in `Cloudflare`:

```go
resolver := httpmw.Resolver{
    Trusted:    proxiesBetweenCloudflareAndYou, // may be empty
    Cloudflare: cloudflareEdges,
}
```

When the walk ends on an edge address, the client is `CF-Connecting-IP`.
A request from anywhere else never has that header read, so a client
connecting directly cannot forge it. A request with no valid
`CF-Connecting-IP`, or with two, keeps the edge address.

## Using the address

`Resolver.Middleware` stores the result in the context:

```go
ip := httpmw.ClientIPFrom(r.Context()) // netip.Addr; invalid without the middleware
```

For rate limiting, group IPv6 clients by network: a single subscriber
usually controls a whole /64. `ratelimit.IPKey` in go-x/ratelimit does
that.
