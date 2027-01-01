# credential

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/credential/core.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/credential/core)

Attach a secret, chosen by reference, to an outgoing HTTP request only for the
hosts it is bound to. Code that decides which credential a request may use
handles references such as `github/readonly`; it never needs the secret.

The module is `credential/core` and its package name is `credential`.

## Install

```sh
go get github.com/aurimasniekis/go-x/credential/core@latest
```

## Usage

```go
import credential "github.com/aurimasniekis/go-x/credential/core"

broker, err := credential.New([]credential.Binding{{
  Ref:      "github/readonly",
  Hosts:    []string{"api.github.com"},
  Scheme:   credential.Bearer,
  Provider: credential.File("/run/secrets/github-token"),
}})
if err != nil {
  return err
}

// A client that authenticates without handling the token.
client := &http.Client{
  Transport: broker.Transport("", "github/readonly", nil),
  CheckRedirect: func(*http.Request, []*http.Request) error {
    return http.ErrUseLastResponse
  },
}

// Or, for code that sends the request itself, such as a proxy:
done, err := broker.Attach(ctx, "", "github/readonly", req)
if err != nil {
  return err
}
res, err := send(req)
status := 0
if err == nil {
  status = res.StatusCode
}
done(status)
```

## What it does

- **Host binding.** A secret is attached only to an https request whose host is
  in the binding: an exact name, an IP address, or `*.example.com` for one
  label. A `Host` field that names another destination is refused.
- **Client credentials are removed** (`Authorization`, `Cookie`, common API
  key headers and any you add) before the broker's own is set.
- **Tenants.** A lookup never crosses tenants.
- **Providers:** `Static`, `Env`, `File` and `Func`. **Schemes:** `Bearer`,
  `Basic`, `Header`, or your own function, for example to sign requests.
- **Refresh.** One provider call at a time per binding, which finishes even if
  the caller gives up. After a 401 the provider is asked for a newer version.
  Material depends only on the binding, never on who asked.
- **Pools.** Several credentials per reference, with cooldown.
- **Audit.** With `WithAudit`, a use that cannot be recorded is refused, unless
  `WithBestEffortAudit` says otherwise.
- **Replace** swaps all bindings at once, and records the change first.

## Pools

Several credentials can stand behind one reference. A member the upstream
refused (401) or limited (429) cools down and later requests take another; the
broker does not send the refused request again, and an exhausted pool refuses.
The base transport may resend an idempotent request by itself, and callers of
one binding can rest its members for each other: see the
[pools guide](docs/pools.md).

```go
pool, err := credential.NewPool([]credential.Member{
  {Name: "account-a", Provider: credential.File("/run/secrets/a")},
  {Name: "account-b", Provider: credential.File("/run/secrets/b")},
}, credential.WithStrategy(credential.RoundRobin))
if err != nil {
  return err
}
binding := credential.Binding{
  Ref: "api", Hosts: []string{"api.example.com"},
  Scheme: credential.Bearer, Pool: pool,
}
```

## Limits

An upstream that echoes request headers hands the secret to whoever reads its
response, and a host check does not limit what a credential can do there. Read
the [security guide](docs/security.md) before using it.

## Guides

- [Providers and refresh](docs/providers.md): files, environment variables,
  settings stores, OAuth accounts and your own sources.
- [Pools](docs/pools.md): several credentials, cooldown and exhaustion.
- [Security](docs/security.md): what is guaranteed, what is not, and audit.

## Testing

Package `credentialtest` has a fake refreshable provider and conformance suites
for your own providers.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
