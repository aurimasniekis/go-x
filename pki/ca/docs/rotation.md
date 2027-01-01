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

Name constraints of **both** roots apply to a client that only knows the old
one, and it enforces them on every new leaf. Narrow them in two rotations if
leaves outside the new set are still needed while old clients run.
`Announce(ctx, domain, ca.Spec{})` keeps name, lifetimes and constraints of
the active generation; any other `Spec` is taken as written. One that permits
more (names, or client certificates after an issuer limited to servers) is
refused with `ErrWiderConstraints` unless it sets `AllowWider`.
`Spec{AllowWider: true}` alone is still "as the active one", as far as a
`Spec` can say it. To drop all name constraints, set `Unconstrained`.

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
| `Announce` | while a generation is announced, or one is retiring beside an active one; and for a wider `Spec` that does not say so |
| `Activate` | until one minute after the announcement (`WithMinAnnounce`), or when `WithActivateCheck` says no |
| `Retire` | until the longest leaf lifetime plus an hour since activation; and, with a cross certificate, until `WithRetireCheck` confirms |

The retire check answers one question: does a client that read its trust store
before `announced` still run? Without a check, a cross-signed root is never
retired.

`Maintain` retires what is due, so with a retire check set the third step
needs no call of yours. It also reports, as an error, a root or an external
issuer that ends within 30 days (`ErrExpiring`) or is not valid now
(`ErrExpired`): send its errors somewhere a person sees them.

These waits are measured with the process's clock. Keep it synchronized: a
jump forward lets `Activate` and `Retire` pass early.

## Several processes

Every process loads the same document and keeps it until a successful
`Reload` or `Maintain`, and at most for the maximum age (24 hours unless
`WithMaxStateAge` says otherwise), after which it reads again or refuses
with `ErrStale`. A change made from an outdated view returns `ErrConflict`:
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

The generation leaves the bundle, its cached leaves are dropped, its keys are
deleted and a pending `Request` is dropped with them. If it was active, the domain issues nothing (`ErrNoActive`)
until you `Announce` and `Activate` another one.

A cross certificate is a second way to trust a generation, and whoever stole
the key may have kept a copy. So the older root that signed it is revoked in
the same write if it is still retiring or announced. Revoking a new generation
right after the switch therefore removes both. `RevokeReport` is `Revoke` that
also says which ones went (`Also`).

`Revoke` returns a `*StillTrustedError` when the revocation is saved but the
keys are still accepted somewhere. It follows every certificate the `Manager`
has been given in this domain, from the revoked issuer, intermediates and root
to the roots in the bundle:

| Case | `SharedRoot` | What to do |
| --- | --- | --- |
| the active generation `Through` cross-signed the revoked one | false | the domain keeps running; `Announce`, `Activate`, then `Revoke` or retire `Through` |
| `Through` shares an external root or intermediate, or its chain has a cross certificate that leads to the revoked keys | true | adopt certificates without it and remove `Through`, or have the owner make new ones |

`ThroughAll` lists every such generation. A root that is itself in the bundle
is trusted in its own right: finding its certificate in the revoked chain is no
reason to report it.

If the call failed in a way that leaves open whether it saved (anything but a
`*StillTrustedError`), `Reload` and call it again. For a generation that is
revoked already it reports the `StillTrustedError` if that still holds, and
`ErrState` otherwise. `Maintain` reports it on every run until it no longer
holds.

Other domains are not looked at. If several share a root or intermediate, check
each of them: revoking in one leaves their clients accepting the leaked key.

For an external root with no other generation, `Revoke` returns nil, but
clients that still trust that root accept the leaked issuer: **it needs a new
root** too.

Then make the other processes `Reload`, and restart the clients that trusted
the root with a new bundle: no list reaches them, and they go on trusting it.
Keeping one domain per tenant limits what one leak affects.
