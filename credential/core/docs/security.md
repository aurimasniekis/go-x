---
title: Security
weight: 20
summary: "What the broker guarantees, what it cannot, and how audit works."
---

## What is guaranteed

- A secret is attached only to a request whose URL host is in the binding,
  whatever the caller asked for. Names are matched as ASCII without case; a
  host with other characters, a trailing dot or an escape is refused.
- The request is https. `WithLoopbackHTTP` allows plain http to `localhost` and
  loopback addresses, for tests.
- The `Host` field, if set, names the same host and port as the URL.
- A scheme that changes the scheme or host of the request is refused.
- A reference of one tenant is not found under another.
- A [pool](pools.md) serves one tenant and one host list, and the broker does
  not send a request again with another of its members.
- A refused request's headers and URL are left as they were, also when a
  scheme, audit sink or observer panics.
- The URL of the request is copied before the credential goes on it, so another
  request that shares it does not get the secret.
- Nothing of a caller's context reaches a provider.
- `Transport` refuses the requests `http.Client` makes to follow a redirect.
- Errors of the broker, observations and audit events carry no secret.

## What is not

- **An upstream that echoes request headers returns the secret** to whoever
  reads the response. Bind only to hosts that do not. The broker does not
  inspect responses.
- **The host check does not limit operations.** A powerful token behind a
  wide path rule gives the caller that power. Prefer narrow upstream tokens.
- **Every port of a bound host** may receive the secret.
- **TLS and name resolution belong to the transport** that sends the request.
  A transport that skips verification, or one you did not write, sees the
  secret. With `Attach`, so does the code that holds the request.
- **`Attach` cannot stop redirects.** Send the request without following them.
  Go keeps some headers on redirects, including custom ones such as
  `X-Api-Key`.
- **Headers only.** A client credential in the query or the body is not removed,
  nor is a header the broker does not know: add those with
  `WithCredentialHeaders`, including the headers of your other `Header`
  bindings.
- **One request, once.** The base transport may [send an idempotent request
  again](pools.md#resends-by-the-base-transport) with the same credential.
- **A [pool](pools.md#lockout-by-a-caller) can be locked out** by a caller who
  makes the upstream answer 401 or 429: its members rest for everyone who uses
  the binding.
- **Your own code** can observe the secret: a provider, a scheme, a base
  transport, or an `httptrace` hook on a request's context.
- **Memory is not wiped.** Go strings cannot be reliably erased.
- **Printing.** `Material` prints as redacted. In an unexported field of your own
  struct, `fmt` cannot call its methods; `%v`, `%+v` and `%#v` still hide the
  secret, but `%s`, `%q` or `%t` on a struct that also holds numbers can print
  it. The transport of `Broker.Transport` prints as `credential.Transport`; in
  an unexported field it prints the tenant, the reference and addresses.

## Wildcards

`*.example.com` matches `a.example.com`, not `example.com` and not
`b.a.example.com`. A wildcard over a single label (`*.com`) or a common country
second level (`*.co.uk`) is refused. That is a guess, not the Public Suffix
List: `*.github.io` or a cloud provider's shared domain are accepted and would
send the secret to anyone's subdomain. Pass the list, for example from
`golang.org/x/net/publicsuffix`, with `WithPublicSuffix`:

```go
credential.WithPublicSuffix(func(domain string) bool {
    suffix, _ := publicsuffix.PublicSuffix(domain)
    return suffix == domain
})
```

## Audit

`WithAudit` takes an [`audit`](../../../audit) recorder. Every use records a
`credential.use` event with the reference, tenant, host and method, before
`Attach` returns. **If that fails, the request is refused** with `ErrAudit`.
`WithBestEffortAudit` lets it through instead and counts the loss
(`Broker.AuditLost`, `Observation.AuditLost`). Refusals and upstream 401s are
recorded too; a lost record of those is only counted.

A refusal has one of these reasons: `unknown_ref`, `insecure`,
`host_not_bound`, `invalid_request`, `unavailable` (also a request canceled
while it waited), `scheme_failed` or `redirect`. An upstream 401 has
`upstream_refused`, and an exhausted [pool](pools.md) `pool_exhausted`. A method that is not a token of at most 32 bytes is
refused and left out of the record, and a tenant is cut to 256 bytes, so that a
caller cannot push the host out of an event.

`Broker.Replace` records a `credential.bindings.replace` event with the
references, tenants and hosts of the new set, **before** it swaps; if that
fails, the old set stays (with `WithBestEffortAudit` the swap happens and the
loss is counted). Bindings that do not fit the recorder's default detail limit
are counted in `omitted`; a recorder with a lower limit replaces the details
with its truncation marker. The actor comes from the context. `New` records
nothing about the first set. Calls of `Replace` wait for each other's record
whatever their contexts say, and the audit sink must not call `Replace`.

The record of a use says that the credential was put on a request, not that
the request was sent or what it did. Without `WithAudit` nothing is recorded.
