# network/dns

A small DNS server whose answers are decided by a function, for split DNS,
gateways, development domains and tests, and a caching forwarder for the
program's own lookups. Package `dns`.

- UDP and TCP, A and AAAA answers, "no data" for every other record type.
- Two handlers: `Arrival` answers allowed names with the address the query
  arrived at, `Zone` answers a fixed table with one-label wildcards.
- Per-socket and per-listener query rate and concurrency limits, a connection
  limit and timeouts.
- Behind address translation `Arrival` answers with the address after the
  translation; [answering queries](docs/answers.md) shows what to do.
- An observer that reports the name, type and outcome of every message.
- `Forwarder`: lookups at configured resolvers with a bounded cache, TTL
  bounds, negative caching and one lookup at a time per name and record type.

The server is not a resolver: by itself it never looks anything up and does not
forward.

## Install

```sh
go get github.com/aurimasniekis/go-x/network/dns
```

The one third-party dependency is
[`golang.org/x/net/dns/dnsmessage`](https://pkg.go.dev/golang.org/x/net/dns/dnsmessage),
the Go team's DNS message parser. The examples also use
[netpolicy](../../netpolicy).

## Usage

```go
handler := dns.Zone(map[string][]netip.Addr{
    "db.internal":    {netip.MustParseAddr("10.0.0.5")},
    "*.svc.internal": {netip.MustParseAddr("10.0.0.6")},
}, nil) // nil: other names do not exist

server, err := dns.NewServer(handler)
if err != nil {
    return err
}

var lc net.ListenConfig

pc, err := lc.ListenPacket(ctx, "udp", "127.0.0.1:5353")
if err != nil {
    return err
}

l, err := lc.Listen(ctx, "tcp", "127.0.0.1:5353")
if err != nil {
    return errors.Join(err, pc.Close())
}

done := make(chan error, 2)
go func() { done <- server.ServePacket(ctx, pc) }()
go func() { done <- server.Serve(ctx, l) }()

// Both run until ctx ends or their socket fails.
return errors.Join(<-done, <-done)
```

Serve both protocols: a response too large for UDP is marked truncated, and
the client then asks again over TCP.

## Looking names up

A gateway, or any program that connects somewhere on behalf of someone else,
looks names up with `Forwarder.LookupNetIP`. That is its way in: it has the
method of [`net.Resolver`](https://pkg.go.dev/net#Resolver.LookupNetIP), and
it accepts names with or without a trailing dot.

```go
forwarder, err := dns.NewForwarder([]netip.AddrPort{
    netip.MustParseAddrPort("192.0.2.53:53"),
    netip.MustParseAddrPort("198.51.100.53:53"),
})
if err != nil {
    return err
}

addrs, err := forwarder.LookupNetIP(ctx, "ip", "api.example.com.")
if err != nil {
    return err
}

// The addresses may be private. Check each one as it is dialled.
var policy netpolicy.Policy
dialer := net.Dialer{Control: policy.DialControl()}
conn, err := dialer.DialContext(ctx, "tcp", netip.AddrPortFrom(addrs[0], 443).String())
```

A `Forwarder` is also a `Handler`, but it refuses every name unless
`WithServedNames` accepts it. Do not give it to a server that untrusted
clients can reach; the [forwarding guide](docs/forwarding.md) says why.

## Guides

- [Answering queries](docs/answers.md): handlers, names, record types and
  failures.
- [Serving](docs/serving.md): sockets, limits, observing and what is not
  covered.
- [Forwarding](docs/forwarding.md): the program's own lookups, the cache, and
  private addresses.

## Links

- [API reference](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/dns)
- [Changelog](CHANGELOG.md)
