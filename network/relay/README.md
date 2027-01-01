# network/relay

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/network/relay.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/relay)

Carry connections from an isolated network to a remote listener over TLS 1.3,
keeping the address that was dialed, with DNS over UDP turned into a framed
stream.

## Install

```sh
go get github.com/aurimasniekis/go-x/network/relay@latest
```

## Usage

The relay is a trusted process with two networks: the one of the workload,
which has no route anywhere, and one from which it reaches the gateway.

```go
// Next to the workload.
err := relay.Run(ctx, relay.ClientConfig{
    Listen:  netip.MustParseAddr("10.88.0.2"), // on the workload's network
    Ports:   []uint16{80, 443},
    DNS:     true,
    Gateway: "gateway.example.com:8443",
    TLS:     &tls.Config{RootCAs: roots},
    Token:   func(context.Context) (string, error) { return lease.Token() },
})
```

```go
// The gateway.
l, err := relay.NewListener(inner, serverTLS, relay.WithAuthorizer(checkToken))
if err != nil {
    return err
}
go func() { errs <- dnsServer.Serve(ctx, l.Service(relay.DNS)) }()
go func() { errs <- serveTCP(ctx, l.Service(relay.TCP)) }()
err = l.Serve(ctx)
```

Every accepted [Conn](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/relay#Conn)
is one connection of the workload. Its `LocalAddr` is the address and port the
workload connected to, and `Token` says which relay it came through.

## What the gateway can rely on

- **The relay vouches for `LocalAddr`.** The listener cannot check the address.
  It is as trustworthy as the holder of the token: whoever has one can claim
  any address. Keep the token away from the workload, give each workload its
  own, and let it expire.
- **A refused stream carries nothing of the workload.** The relay sends
  workload bytes only after the gateway accepted the stream, and only to a
  gateway whose certificate it verified over TLS 1.3.
- **The relay goes nowhere else.** It dials only `Gateway`, and looks up no name
  a workload asks for. On the workload's side it serves one interface: on Linux
  its sockets are bound to the interface that holds `Listen`, and connections
  and datagrams from outside that network are dropped, so a forged source does
  not make it send elsewhere and the other networks of the relay cannot use it.
- **A cut stream is not a finished one.** `Read` returns `io.EOF` only after the
  other side ended the stream in order. `Close` is such an end: a gateway whose
  upstream broke calls `Abort`, and the workload sees a reset.

## Limits

| Where | Limit | Default |
| --- | --- | --- |
| Listener | connections not yet at `Accept` (`WithMaxPending`) | 256 |
| Listener | time to reach `Accept` (`WithHandshakeTimeout`) | 10 s |
| Listener | time for the authorizer, within that (`WithAuthorizeTimeout`) | 3 s |
| Relay | time to get a stream accepted (`HandshakeTimeout`) | 10 s |
| Relay | TCP streams at once (`MaxStreams`) | 1024 |
| Relay | streams being opened at once (`MaxOpening`) | 32 |
| Relay | wait for one of those turns | half of `HandshakeTimeout` |
| Relay | use of one stream for DNS over UDP (`DNSStreamAge`) | 5 min |
| Relay | TCP stream without a byte either way (`IdleTimeout`) | 1 h |
| Relay | DNS queries waiting for an answer, more get SERVFAIL | 512 |
| Both | frame with the token | 4 KiB |

What the module does not do:

- A token is checked when a stream is opened. An open TCP stream stays when its
  token expires or is revoked: close the connections to cut them. DNS over UDP
  moves to a new stream, and a new token, after `DNSStreamAge`.
- Without a way to bind sockets to an interface (any system but Linux) `Run`
  has no default listeners: you supply them, and they have to confine
  themselves. Linux before 5.7 needs `CAP_NET_RAW` to bind.
- After `Accept` the listener applies no limit: deadlines and the number of
  connections are up to the server that accepts them.
- The places for pending connections are shared by all relays. A relay opens at
  most `MaxOpening` streams at a time (and one for DNS), and a slow authorizer
  does not make it give one up and take another place: with the default
  timeouts a busy workload holds no more places than that. This rests on an
  authorizer that returns when its context ends, a quick token source, and a
  gateway that accepts the streams it was given; 8 busy relays can still fill
  256 places. Anyone else who reaches the listener can fill them too, without a
  token, and turn relays away for up to the handshake timeout: let only relays
  reach it.
- Without `WithAuthorizer` every stream with a well-formed frame reaches
  `Accept`. Check `Token` there, before the first `Read` or `Write`, for DNS
  streams too.
- The source address of the workload is not carried. `RemoteAddr` is the
  relay.
- UDP is carried for DNS on port 53 only. Answers over 512 bytes, or over the
  size the query announces (at most 1232), are truncated, and the client asks
  again over TCP.

## Guides

- [Running a relay](docs/running.md): addresses, tokens, limits and failures.
- [The gateway side](docs/gateway.md): accepting streams and checking tokens.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
