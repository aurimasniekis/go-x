---
title: Forwarding
weight: 3
summary: "The program's own lookups: resolvers, cache, limits, and private addresses."
---

A `Forwarder` asks configured recursive resolvers for `A` and `AAAA` records
and caches the answers. It is meant for a program that connects somewhere
itself, such as a gateway looking up the destination of a request.

## The gateway's way in

Use `LookupNetIP`. It has the same method as `*net.Resolver`, so a
`*Forwarder` fits wherever a resolver with that method is taken, such as
`WithResolver` of the [gateway/core](../../../gateway/core) module.

- `network` is `ip`, `ip4` or `ip6`. With `ip` the IPv4 addresses come first;
  they are not sorted in any other way.
- A trailing dot is optional, and case does not matter. No search domain is
  added, no hosts file is read and no name is special: `localhost` is asked
  like any other.
- An IP address is returned as it is, without a lookup.
- With `ip` both types are asked at the same time and the call waits for both.
  If one fails and the other has addresses, those are returned.

Errors are `*net.DNSError` values that also match a sentinel:

| Sentinel | Meaning |
| -------- | ------- |
| `ErrNotFound` | no such name, or no address of the family (`IsNotFound`) |
| `ErrUpstream` | no resolver gave a usable answer in time, or the clock or random source panicked (`IsTemporary`) |
| `ErrBusy` | too many lookups under way (`IsTemporary`) |
| `ErrInvalidName` | not a name that can be asked |
| `ErrNoResolver` | the zero `Forwarder` |
| `context.Canceled`, `context.DeadlineExceeded` | the caller's context ended; a lookup that timed out matches the latter too |

## Private addresses

A forwarder does not filter: whoever controls a name can make it resolve to
`127.0.0.1`, to `10.0.0.5` or to a cloud metadata address, at any time
(DNS rebinding). Checking the name, or a lookup made earlier, does not help.
Check the literal address of every connection attempt, which is what
[netpolicy](../../../netpolicy) does:

```go
var policy netpolicy.Policy // public addresses only
dialer := net.Dialer{Control: policy.DialControl()}

addrs, err := forwarder.LookupNetIP(ctx, "ip", host)
if err != nil {
    return nil, err
}

for _, addr := range addrs {
    // A refused address fails here with netpolicy.ErrBlockedAddress,
    // before a packet is sent to it.
    conn, err = dialer.DialContext(ctx, "tcp", netip.AddrPortFrom(addr, port).String())
    if err == nil {
        break
    }
}
```

`netpolicy.Policy.Client` looks names up itself and does not take a
`Forwarder`. It needs no help to refuse private addresses; to use a forwarder's
answers with it, build your own transport around a dialer like the one above.
`gateway/core` checks the addresses it dials with its own network policy.

## Never a resolver for workloads

The server module's job next to an untrusted workload is to answer names with
addresses it decides, without looking anything up (`Arrival`, `Zone`). A server
that forwards lets its clients send data to whoever answers for a name, inside
the names they ask.

So `Forwarder.Resolve`, which makes a forwarder a `Handler`, refuses by
default: every name does not exist, and nothing is sent, not even when the
answer is already cached. That holds for a forwarder passed to `NewServer` or
used as the `next` of a `Zone` by mistake.

`WithServedNames` opens it for the names its function accepts, for split DNS in
a network you trust:

```go
forwarder, err := dns.NewForwarder(resolvers,
    dns.WithServedNames(func(_ context.Context, q dns.Query) (bool, error) {
        return q.Name == "mirror.example.com", nil
    }))
```

Only `A` and `AAAA` are looked up; other types have no data. A function that
accepts a whole domain lets clients send data to that domain's name servers.

## Resolvers

Give one to eight addresses with ports. They are asked in the order given, each
at most twice per lookup. The next one is asked when one does not answer in
time, answers with an error code such as `SERVFAIL` or `REFUSED`, sends a
message that cannot be used, or answers with nothing while it neither recurses
nor is authoritative. The first `NXDOMAIN` or empty answer counts: the others
are not asked.

A truncated answer is asked again from the same resolver over TCP.

The first time a lookup asks a resolver, the attempt gets the attempt timeout or,
if that is less, an equal part of the lookup timeout that is left for the
resolvers not yet asked. So each is asked even when those before it are silent.
With the defaults and three silent resolvers, each gets about 1.7 of the 5
seconds; with eight, about 0.6 seconds. Time a resolver does not use goes to the
later ones. Raise `WithLookupTimeout` if that is too short for your resolvers.

## The cache

One entry per name and record type, the least recently used one making room.

| Option | Default | Meaning |
| ------ | ------- | ------- |
| `WithCacheSize` | 4096 | answers kept; 0 turns the cache off |
| `WithTTLBounds` | 5 seconds to 1 hour | positive answers are kept this long at least and at most |
| `WithNegativeTTL` | 30 seconds | cap for negative answers; 0 turns them off |
| `WithMaxLookups` | 256 | lookups under way; further ones get `ErrBusy` |
| `WithAttemptTimeout` | 2 seconds | one resolver, one attempt, at most |
| `WithLookupTimeout` | 5 seconds | one lookup over all attempts |

- The TTL of an answer is the smallest of its records, including the `CNAME`
  records that led there. The minimum raises it, so a name that changes faster
  is seen late.
- A negative answer is kept as long as its `SOA` record says, up to the cap.
  Without an `SOA` record it is not kept. This package's own `Server` sends
  none. The minimum TTL does not apply.
- Failures are not kept.
- Callers who ask for the same name and type while a lookup is under way wait
  for it and share its outcome. A caller whose context ends leaves; the lookup
  goes on until it has an answer or the lookup timeout passes.

## What is accepted from a resolver

Answers are treated as untrusted input:

- Each attempt uses a new socket connected to the resolver, so datagrams from
  elsewhere do not arrive, and a new random message ID.
- A datagram that is not a response with that ID and exactly that question is
  ignored, and so is one over 1232 bytes.
- Over TCP at most 16 KiB are read.
- A response may hold 128 answer records and 32 each of authority and
  additional records. The `CNAME` chain may have 8 links and must be in the
  response; addresses of other names are ignored.
- At most 32 addresses of a type are kept. IPv4-mapped `AAAA` records are
  dropped.

## Not covered

- The messages are neither encrypted nor signed, and DNSSEC is not checked.
  Whoever is on the path to a resolver, or guesses the ID and port, can forge
  answers. Use resolvers you reach over a network you trust, and let TLS prove
  who you talk to.
- Resolvers are not ranked: a dead first one costs its attempt timeout on every
  lookup that is not cached.
- Anyone who can make the program look up names of their choice can fill the
  lookups under way and push entries out of the cache. Limit who can, and how
  often.
- There is no observer and no metrics for lookups.
