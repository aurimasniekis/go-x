# pki/ca

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/pki/ca.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/pki/ca)

Certificate authorities per trust domain: create or adopt, issue and cache
leaves, rotate with overlap and revoke.

Use it for internal TLS between services, development and test CAs, or a
component that has to present certificates for hosts chosen at run time. It
is built on the standard library's `crypto/x509`.

## Install

```sh
go get github.com/aurimasniekis/go-x/pki/ca@latest
```

## Usage

```go
store, err := ca.NewDir("/var/lib/app/ca") // or ca.NewMemory()
if err != nil {
    return err
}
defer store.Close()

m, err := ca.New(store, kr.Sealer("pki-ca"), ca.WithRecorder(rec))
if err != nil {
    return err
}
_, err = m.Create(ctx, "internal", ca.Spec{PermittedDNS: []string{"internal.example.com"}})
if err != nil && !errors.Is(err, ca.ErrExists) {
    return err
}

server := &tls.Config{
    MinVersion: tls.VersionTLS12,
    GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
        // Clients that dial an address send no name: pass the address then.
        return m.Certificate(hello.Context(), "internal", hello.ServerName)
    },
}

// What clients have to trust. The sequence rises when it may have changed.
roots, sequence, err := m.Roots(ctx, "internal")

// From a periodic job, at least hourly.
err = m.Maintain(ctx)
```

## How it works

| | Managed domain | Adopted domain |
| --- | --- | --- |
| Made with | `Create` | `Adopt`, or `Request` and `Install` |
| Root key | sealed in the store | stays with its owner |
| Issuer | renewed by `Maintain`, 30 days by default | another generation |
| Root rotation | `Announce`, `Activate`, `Retire` | `Adopt` again, `Activate`, `Retire` |

A domain moves through numbered **generations**: announced, active, retiring,
retired or revoked. At most one is active, and only it signs. There is none
after the active one was revoked, until another is activated, and none before
the first certificate of a `Request` is installed.

Leaves are P-256, for one name or address through `Certificate`, valid 24
hours from now and backdated five minutes. They are cached (4096 at most),
renewed at half their life, issued once for concurrent callers and never
outlive their issuer or root.

Each domain is one document in the `Store`, saved with compare-and-swap. That
one write is what makes a change happen. Private keys in it are sealed, bound
to domain, generation and role.

## Audit

With `WithRecorder`, lifecycle changes (`ca.create`, `ca.adopt`,
`ca.request`, `ca.issuer.renew`, `ca.announce`, `ca.activate`, `ca.retire`,
`ca.revoke`) happen only if they can be recorded. Issued certificates
(`ca.certificate.issue`) are counted when lost (`LostAuditEvents`), or
required with `WithStrictAudit`. An event is written before the save; a
failed save adds an event with outcome failure, and a process that dies in
between leaves a record of a change that did not happen.

## Limits

- **No CRL, OCSP or ACME.** A client that trusts a revoked root goes on
  trusting it until it reads its trust store again.
- **Other processes** keep issuing with what they loaded, a revoked
  generation included, until their next `Reload` or `Maintain`.
- **The store is trusted for integrity.** Sealing keeps keys secret and in
  their place; it does not stop somebody who can write the store from adding
  a root of their own or putting an old document back. Deleted keys remain in
  backups and old copies.
- **It signs what it is asked to.** `Certificate` issues for any valid host,
  so limit who can ask, for example with your own check before it or with name
  constraints.
- **Restoring the store** from a backup needs a restart: a running Manager
  does not go back to a version it has replaced.
- **Name constraints** are opt-in (`Spec.PermittedDNS`, `ExcludedDNS`).
  DNS constraints do not restrict addresses or URIs, and not every client
  enforces constraints on a root.
- **A Signer** is checked for what it returns, not for what else it signs; it
  has to enforce its own limits.
- **Resealing** is not offered: a root key stays sealed with the key version
  it was made with, so keep old sealing keys while documents use them.
- Go cannot reliably erase keys from memory.

## Guides

- [Rotate and revoke roots](docs/rotation.md): the overlap, its conditions,
  several processes and a leaked key.
- [Seal keys with keyring](docs/keyring.md).
- [Keep the root offline](docs/offline-root.md): have your issuer signed by
  a root this process never sees.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
