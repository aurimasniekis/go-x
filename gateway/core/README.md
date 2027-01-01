# gateway/core

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/gateway/core.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core)

A forward proxy that identifies each client, decides every request, attaches
credentials and cuts connections that are no longer allowed. The package name
is `gateway`.

Clients use it through `HTTP_PROXY` and `HTTPS_PROXY`. The application says who
a client is and what it may do; the gateway enforces it:

- **Refuses by default.** No authenticator, no decider or an empty verdict
  means no.
- **Inspects TLS by default.** Tunnels are opt-in, and failed inspection never
  becomes a tunnel.
- **Judges what it sends.** Hosts and paths are normalized; forms that a server
  could read in two ways are refused.
- **Blocks internal addresses**, and its own, at dial time, through
  [netpolicy](../../netpolicy).
- **Revokes.** Open requests, streams and tunnels are decided again when the
  policy changes, and cut when an identity is disconnected or expires.

## Install

```sh
go get github.com/aurimasniekis/go-x/gateway/core@latest
```

## Usage

```go
g, err := gateway.New(
    gateway.WithAuthenticator(auth),  // who is connecting
    gateway.WithDecider(decider),     // may this operation run
    gateway.WithCertificates(ca),     // for TLS inspection
    gateway.WithCredentials(broker),  // secrets the client never sees
    gateway.WithAudit(recorder),
)
if err != nil {
    return err
}
server := &http.Server{
    Addr:              "127.0.0.1:3128",
    Handler:           g, // the whole handler: no router in front
    ReadHeaderTimeout: 10 * time.Second,
    IdleTimeout:       2 * time.Minute,
}
```

A decider judges one normalized operation:

```go
func decide(ctx context.Context, op gateway.Operation, first bool) (gateway.Verdict, error) {
    switch {
    case op.Host != "api.example.com":
    case op.Protocol == gateway.ProtocolConnect && op.WillInspect:
        // The CONNECT of an https client, which has no method or path yet.
        // Allowing it allows no request: each one is decided below.
        return gateway.Verdict{Allow: true}, nil
    case op.Protocol == gateway.ProtocolHTTP && op.Method == http.MethodGet:
        return gateway.Verdict{Allow: true, Credential: "api/readonly"}, nil
    }
    return gateway.Verdict{Reason: "not allowed"}, nil
}
```

A credential is only used when `WithAudit` can record it.

The module has no certificate authority and no credential store: it declares
the [Certificates](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Certificates)
and [Credentials](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Credentials)
interfaces. Package `gatewaytest` has fakes, including a throwaway CA.

## Limits

- An allowed destination that accepts data can receive any data.
- A tunnel shows only the host, the port, the time and byte counts.
- Bytes already sent stay sent: a cut request may have taken effect upstream.
- A new policy reaches open flows one after another, not at once.
- No WebSocket or other protocol upgrade, no transparent mode, no DNS, UDP or
  HTTP/3.

## Guides

- [Running the gateway](docs/running.md): server settings, identities,
  certificates and shutdown.
- [Decisions](docs/decisions.md): operations, verdicts, TLS modes, refusals,
  credentials and audit.
- [Revocation](docs/revocation.md): what cuts an open connection, and how fast.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
