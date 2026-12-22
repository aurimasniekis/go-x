# netpolicy

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/netpolicy.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/netpolicy)

An outbound HTTP policy for fetching URLs an attacker may choose: OpenID
Connect discovery and key sets, OAuth client metadata documents, webhooks.
It refuses loopback, private, link-local, CGNAT and other internal
addresses **when the connection is made**, so DNS rebinding cannot get
around it. It uses no proxy, follows no redirects, requires TLS 1.2,
bounds response bodies and never puts a URL's path or query in an error.
Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/netpolicy@latest
```

## Usage

The zero `Policy` is the safe default: https only, public addresses only.
Build one client and reuse it:

```go
var policy netpolicy.Policy
client := policy.Client(10 * time.Second)

f, err := policy.Fetch(ctx, client, issuer+"/.well-known/openid-configuration", 64<<10)
switch {
case errors.Is(err, netpolicy.ErrBlockedAddress), errors.Is(err, netpolicy.ErrScheme):
    // the URL points somewhere it must not
case errors.Is(err, netpolicy.ErrTooLarge):
    // the document is larger than 64 KiB
case err != nil:
    // network failure, non-2xx status (*netpolicy.StatusError), ...
}
_ = f.Body
```

`policy.Client` returns an ordinary `*http.Client`, so libraries that take
one (OAuth and OIDC clients, webhook senders) get the same protection.
Check URLs you pass to it yourself with `policy.CheckURL(u)`.

Relax the policy only as far as needed:

```go
dev := netpolicy.Policy{
    AllowPrivate: true,                                              // loopback, RFC 1918, ...
    AllowHTTP:    func(host string) bool { return host == "localhost" },
}

prod := netpolicy.Policy{
    PrivatePrefixes: []netip.Prefix{netip.MustParsePrefix("10.0.5.20/32")}, // one internal IdP
    ExtraRoots:      []*x509.Certificate{internalCA},
}
```

There are three ways to reach internal addresses:

| Field | Opens | Link-local and cloud metadata |
| ----- | ----- | ----------------------------- |
| `AllowPrivate` | every private address | stay blocked |
| `PrivatePrefixes` | private addresses inside the listed ranges | stay blocked, even with `0.0.0.0/0` and `::/0` |
| `AllowPrefixes` | every address inside the listed ranges | **opened** if listed |

Use `PrivatePrefixes` when the ranges come from configuration you do not
fully control.

To keep a provider's advertised endpoints on its own site:

```go
if !netpolicy.SameSite(issuerURL, jwksURL, publicsuffix.List) { // or nil for the strict rule
    return errors.New("jwks_uri is not on the issuer's site")
}
```

## Behaviour

- **Addresses**: the full table of what is blocked, and why, is in the
  [address rules](docs/addresses.md) guide. IPv4-mapped, NAT64 and 6to4
  addresses are judged by the IPv4 address they carry. Teredo addresses are
  never public, and are refused outright when the embedded client IPv4
  address is never allowed. NAT64 local-use (`64:ff9b:1::/48`) addresses
  are never public and are read in every RFC 6052 layout. Zones are ignored.
- **Checked at dial time**: `Client` checks the resolved address of every
  connection attempt, immediately before connecting. `CheckURL` checks only
  IP-literal hosts; names are left to the dialer.
- **No proxy, no redirects**: `HTTP_PROXY` and friends are ignored. A 3xx
  response is returned as it is by `Client` and as a `*StatusError` by
  `Fetch`.
- **Streaming and custom clients**: `StreamingClient` has no total
  timeout (header timeout only); `Transport` and `DialControl` give you
  the guarded transport or dial check for a client or dialer of your own.
- **Trusted endpoint**: `TrustedEndpoint(baseURL)` returns a policy that
  allows plain http and a loopback or private address for that one host,
  nothing else. See [Streaming and trusted endpoints](docs/streaming.md).
- **Bounded**: `Fetch` reads at most `maxBytes` (default 1 MiB), response
  headers are limited to 64 KiB, and the client has a total timeout
  (default 30 s).
- **Errors**: never contain a URL's path, query or user information, which
  often carry tokens.

The [threat model](docs/threat-model.md) says what the module defends
against and what it leaves to you; [fetching](docs/fetching.md) covers
clients, errors and common integrations.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
