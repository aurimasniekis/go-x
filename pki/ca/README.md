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
issued once for concurrent callers and never outlive their issuer or root.
Past half its life a leaf is renewed beside the callers, who get the cached
one at once while it is valid; a failed renewal is tried again half a minute
later. With less than a minute left they wait for the new one instead, and get
the old one only if that fails. At most 64 issues run at a time
(`WithIssueLimit`), the others wait, and one that nobody waits for any more is
canceled. A quarter of them is reserved for hosts with a cached leaf, so that
requests for new names cannot hold up their renewals.

Each domain is one document in the `Store`, saved with compare-and-swap. That
one write is what makes a change happen. Private keys in it are sealed, bound
to domain, generation and role.

A panic or `runtime.Goexit` in your code (the store, sealer, recorder or
clock) passes through the `Manager`, and you may recover it. A change that it
cuts short after the save started is treated like a failed save: the
`Manager` forgets the domain, so its next use reads the saved state or fails.
The change may be saved all the same, so check before you repeat it.

## Revoking

`Revoke` takes the generation's root out of the bundle, together with every
older root that cross-signed it and is not active (`RevokeReport` names
them). It then looks whether the key of the revoked issuer, of an intermediate
or of the root still verifies against what is left, through any certificate the
Manager was ever given in this domain. If it does, `Revoke` says so with a
`*StillTrustedError` after it saved the revocation:

```go
err := m.Revoke(ctx, "internal", number, "key leaked")
if still, ok := errors.AsType[*ca.StillTrustedError](err); ok {
    // Revoked, but still.Through's root accepts the keys.
} else if err != nil {
    return err // not known to be saved: Reload and call it again
}
```

- The **active** generation cross-signed the revoked one: rotate, then remove
  it.
- The trust runs through somebody else's certificates: a root or intermediate
  that another generation shares, or a cross certificate in its chain.
  **A leaked issuer under an external root needs a new root** (or its owner's
  own revocation). The same holds when it was the only generation: clients
  that trust that root for other reasons still accept the leaked key.

Calling `Revoke` again for a revoked generation changes nothing and reports
what is true now, and `Maintain` reports keys that are still accepted until
they no longer are. Keys of a revoked generation cannot be adopted into the
domain again. Certificates the Manager never saw, such as a cross certificate
handed only to clients, are not considered.

Domains are judged one at a time. For a root or intermediate that several of
them share, look at each: revoking in one says nothing about the others, whose
clients go on accepting the leaked key.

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
  generation included, until their next successful `Reload` or `Maintain`.
  One that cannot read the store refuses with `ErrStale` after 24 hours
  (`WithMaxStateAge`). That default rides out a store outage of a day and
  equals the leaf lifetime; shorten it if a revocation must reach a cut-off
  process sooner.
- **The store is trusted for integrity.** Sealing keeps keys secret and in
  their place; it does not stop somebody who can write the store from adding
  a root of their own or putting an old document back. Deleted keys remain in
  backups and old copies.
- **The issue limit is shared.** The reserved share covers hosts that have a
  cached leaf; after a change to the domain, or once a flood of new names has
  pushed a leaf out of the cache, the host waits like any other. A name still
  in the cache counts as known after its leaf has ended, so many such names
  asked for again at once can hold up a host whose leaf has ended too. With a
  limit of one there is no share.
- **A retired generation cannot be revoked.** If the issuer of a retired
  generation below a live external root leaks, `Adopt` does not know to refuse
  it.
- **It signs what it is asked to.** `Certificate` issues for any valid host.
  With `GetCertificate` the client chooses the name, so unauthenticated
  clients can cause signing (with a remote `Signer`, calls to it), evict
  cached leaves and fill the audit log. Check the name before you call, or
  constrain the CA. No public suffix list is consulted: `*.co.uk` is signed
  like any other name.
- **Clocks matter.** One that jumps forward lets `Activate` and `Retire`
  pass early; one before a root's start gives `ErrExpired`.
- **Restoring the store** from a backup needs a restart: a running Manager
  does not go back to a version it has replaced.
- **Name constraints** are opt-in (`Spec.PermittedDNS`, `ExcludedDNS`).
  DNS constraints do not restrict addresses or URIs, and not every client
  enforces constraints on a root. `Adopt` and `Install` do not compare them
  with those of the domain's other generations. `Announce` does: permitting
  more takes `Spec.AllowWider`, and having no name constraint after a CA that
  has one takes `Spec.Unconstrained`.
- **A Signer** is checked for what it returns, not for what else it signs; it
  has to enforce its own limits.
- **Resealing** is not offered: a root key stays sealed with the key version
  it was made with, so keep old sealing keys while documents use them.
- Go cannot reliably erase keys from memory.

## Upgrading

The stored document has a format number, and a reader refuses a format or a
field it does not know. A release that changes the stored shape raises the
number and says so in the changelog: stop every process that writes the
store, or upgrade all of them, before the first one makes a change. Old
processes then fail closed; they do not overwrite what they cannot read.

## Guides

- [Rotate and revoke roots](docs/rotation.md): the overlap, its conditions,
  several processes and a leaked key.
- [Seal keys with keyring](docs/keyring.md).
- [Keep the root offline](docs/offline-root.md): have your issuer signed by
  a root this process never sees.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
