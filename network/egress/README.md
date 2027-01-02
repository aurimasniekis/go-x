# network/egress

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/network/egress.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/egress)

Policy-driven decisions for a forward proxy. A `Decider` implements the
decider of [gateway/core](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core)
from:

- a live rule set of [policy/core](https://pkg.go.dev/github.com/aurimasniekis/go-x/policy/core),
  served by [policy/live](https://pkg.go.dev/github.com/aurimasniekis/go-x/policy/live),
- an emergency document that only restricts,
- single-use approvals of [approval/core](https://pkg.go.dev/github.com/aurimasniekis/go-x/approval/core),
- references to credentials that a
  [credential/core](https://pkg.go.dev/github.com/aurimasniekis/go-x/credential/core)
  broker attaches.

Rules also judge [service endpoints](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Gateway.NewEndpointHandler)
by name, set and remove headers of the request and the response, and limit the
response. `Explain` says which rules decide an operation, without side effects.

A WebSocket upgrade that the gateway sees runs only if a rule says so, with the
obligation `websocket.allow`; an ordinary allow of a request never permits one.
A tunnel (a `CONNECT`, a transparent TLS connection or a forwarded port) is
opaque and can carry a WebSocket without the obligation.

Clients of the explicit proxy, of a transparent listener and of a forwarded
port are judged the same way.

Every failure refuses: rules that are missing or stale, a rule that fails, an
approval store that does not answer, and an operation of a kind the package
does not know.

## Install

```sh
go get github.com/aurimasniekis/go-x/network/egress@latest
```

## Usage

```go
load := func(ctx context.Context, have uint64) (live.Snapshot[*egress.Rules], error) {
    // Read the policies, return live.ErrUnchanged if have is current, and
    // compile them with egress.Compile.
}
rules, err := live.New(load)
// The emergency document has its own loader and a shorter maximum age.
emergency, err := live.New(loadEmergency, // ends in egress.CompileEmergency
    live.WithMaxAge(10*time.Second), live.WithInterval(2*time.Second))

// State each maximum age: without it open flows are decided again every second.
// With gateway/core up to 0.3.1, declare no longer age than the interval of
// gateway.WithRevalidate, if yours is under a minute: a longer one makes open
// flows be checked less often.
decider, err := egress.New(
    egress.Aged(rules, live.DefaultMaxAge), egress.Aged(emergency, 10*time.Second),
    egress.WithApprovals(approvals))
g, err := gateway.New(
    gateway.WithDecider(decider),
    gateway.WithCredentials(broker),
    gateway.WithAuthenticator(authenticator),
    gateway.WithCertificates(certificates),
    gateway.WithAudit(recorder),
)
rules.OnChange(func(live.Snapshot[*egress.Rules]) { g.Invalidate() })
emergency.OnChange(func(live.Snapshot[*egress.Rules]) { g.Invalidate() })
go rules.Run(ctx)
go emergency.Run(ctx)
```

A rule:

```yaml
apiVersion: policy/v1
id: api
rules:
  - id: read
    when: action == "http.request" && destination.host == "api.example.com" && request.method == "GET"
    result:
      effect: allow
      obligations:
        - type: credential.use
          parameters: {reference: api/readonly}
  - id: write
    when: action == "http.request" && destination.host == "api.example.com" && request.method == "POST"
    result:
      effect: require_approval
      obligations:
        - type: approval.require
          parameters: {approvers: maintainers, valid_for: 10m}
```

Check `Rules.Warnings()` after `Compile`: it names rules that compile but
probably do not do what was meant.

## Guides

- [Writing rules](docs/rules.md): attributes, actions, obligations and
  approvals.
- [TLS inspection](docs/inspection.md): levels, modes and when a tunnel is
  possible.
- [Running it](docs/operating.md): freshness, the emergency document, audit,
  revocation and limits.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
