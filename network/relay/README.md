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
  a workload asks for.
- **A cut stream is not a finished one.** `Read` returns `io.EOF` only after the
  other side ended the stream in order.

## Limits

| Where | Limit | Default |
| --- | --- | --- |
| Listener | connections not yet at `Accept` (`WithMaxPending`) | 256 |
| Listener | time to reach `Accept` (`WithHandshakeTimeout`) | 10 s |
| Relay | time to get a stream accepted (`HandshakeTimeout`) | 10 s |
| Relay | TCP streams at once (`MaxStreams`) | 1024 |
| Relay | TCP stream without a byte either way (`IdleTimeout`) | 1 h |
| Relay | DNS queries waiting for an answer | 512 |
| Both | frame with the token | 4 KiB |

What the module does not do:

- A token is checked when a stream is opened. An open stream stays when its
  token expires or is revoked, and that includes the long-lived stream for DNS
  over UDP. Close the connections to cut them.
- After `Accept` the listener applies no limit: deadlines and the number of
  connections are up to the server that accepts them.
- The places for pending connections are shared: a peer that fills them makes
  the listener turn away others for up to the handshake timeout. Let only
  relays reach it.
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
