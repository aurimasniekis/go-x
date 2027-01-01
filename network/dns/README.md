# network/dns

A small DNS server whose answers are decided by a function, for split DNS,
gateways, development domains and tests. Package `dns`.

- UDP and TCP, A and AAAA answers, "no data" for every other record type.
- Two handlers: `Arrival` answers allowed names with the address the query
  arrived at, `Zone` answers a fixed table with one-label wildcards.
- Per-socket and per-listener query rate and concurrency limits, a connection
  limit and timeouts.
- Behind address translation `Arrival` answers with the address after the
  translation; [answering queries](docs/answers.md) shows what to do.
- An observer that reports the name, type and outcome of every message.

It is not a resolver: it never looks anything up, and it does not forward.

## Install

```sh
go get github.com/aurimasniekis/go-x/network/dns
```

The one dependency is
[`golang.org/x/net/dns/dnsmessage`](https://pkg.go.dev/golang.org/x/net/dns/dnsmessage),
the Go team's DNS message parser.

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

## Guides

- [Answering queries](docs/answers.md): handlers, names, record types and
  failures.
- [Serving](docs/serving.md): sockets, limits, observing and what is not
  covered.

## Links

- [API reference](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/dns)
- [Changelog](CHANGELOG.md)
