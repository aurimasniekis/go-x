---
title: Rotate and revoke roots
weight: 10
summary: "Change the root of a domain without breaking running clients, and what to do when a key leaks."
---

Three things are replaced at different speeds:

| What | How often by default | What clients notice |
| --- | --- | --- |
| Leaf | at half of 24 hours | nothing |
| Issuer | at half of 30 days, by `Maintain` | nothing: it is sent with the leaf |
| Root | 2 years, or after a leak | everything that trusts it |

Nothing rotates a root by itself. Start a rotation well before the root
expires; leaves are cut off at that moment.

## Why a cross certificate

Many programs read their trust store once, at start. A new root in a file
reaches only programs that start later. So `Announce` also signs the new
root's key with the old root, and that cross certificate is sent after the
issuer:

| Client trusts | With cross certificate | Without |
| --- | --- | --- |
| old root | accepted | refused |
| new root | accepted | accepted |
| unrelated root | refused | refused |

The old root needs a path length of at least 2 for this. Managed roots have
it. It is cross-signed only if the active generation is managed and its root
has not expired.

Without a cross certificate (an adopted root, or an old one that expired),
clients that only know the old root fail from `Activate` on, and `Retire`
waits only for the time. Distribute the new root first, and let
`WithActivateCheck` hold the switch back until that is done.

## The steps

```go
next, err := m.Announce(ctx, "internal", ca.Spec{}) // in the bundle, signs nothing
// Hand out m.Roots(ctx, "internal") to whatever starts from now on.
err = m.Activate(ctx, "internal", next.Number) // next signs, the old one is retiring
err = m.Retire(ctx, "internal", next.Number-1) // the old root leaves the bundle
```

| Step | Refused |
| --- | --- |
| `Announce` | while a generation is announced, or one is retiring beside an active one |
| `Activate` | until one minute after the announcement (`WithMinAnnounce`), or when `WithActivateCheck` says no |
| `Retire` | until the longest leaf lifetime plus an hour since activation; and, with a cross certificate, until `WithRetireCheck` confirms |

The retire check answers one question: does a client that read its trust store
before `announced` still run? Without a check, a cross-signed root is never
retired.

`Maintain` retires what is due, so with a retire check set the third step
needs no call of yours.

## Several processes

Every process loads the same document and keeps it until `Reload` or
`Maintain`. A change made from an outdated view returns `ErrConflict`:
reload, look again, retry.

- Make `WithMinAnnounce` longer than the interval at which processes reload,
  so that all of them send the cross certificate chain and hand out both roots
  before the switch.
- Reload at least hourly. `Retire` allows an hour for a process that still
  signs with the old generation.
- Give all of them the same leaf lifetime. `Retire` waits for the longest one
  recorded with a change, not for one that never changed anything.

## A leaked key

```go
err := m.Revoke(ctx, "internal", number, "laptop stolen")
```

The generation leaves the bundle, its cached leaves are dropped and its keys
are deleted. If it was active, the domain issues nothing (`ErrNoActive`)
until you `Announce` and `Activate` another one. A generation cross-signed by
the revoked root loses that cross certificate.

Then make the other processes `Reload`, and restart the clients that trusted
the root with a new bundle: no list reaches them, and they go on trusting it.
Keeping one domain per tenant limits what one leak affects.
