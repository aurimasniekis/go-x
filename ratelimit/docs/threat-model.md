---
title: Threat model
weight: 40
summary: "What the limiters protect against, the assumptions they rely on, how they fail, and the attacks they leave to other layers."
---

This page states what `ratelimit` is designed to stop and what it is not,
so you can decide what else your application needs.

## Assets and attackers

The limiters protect credentials (passwords, one-time codes, recovery
codes) against guessing, and endpoints against being flooded. The
attacker can send many requests, from many addresses, with any keys the
application derives from input (login names, client IDs), in parallel
and over a long time. They cannot read your database or forge the client
address your proxy setup establishes.

## What is covered

| Threat | Defence |
| ------ | ------- |
| Guessing one account's password from one address | `Backoff` with the account and network keys |
| Guessing one account from many addresses | the account key: its delay grows whatever the address |
| Spraying one password over many accounts | the network key, with IPv6 keyed by /64 |
| Switching IPv6 addresses inside one allocation | `IPKey` keys a whole /64 |
| Racing many parallel guesses past the check | `Locks` around check, attempt and record; `Fail` never loses a count within a process |
| Restarting the service to clear counters | `Backoff` keeps its state in your store |
| Flooding an endpoint from one client | `Bucket` or `Window` per key |
| Flooding from many clients | `WithCeiling` |
| Exhausting memory with fresh keys | `WithMaxKeys`: bounded maps and a shared overflow entry |
| Resetting a victim's limit by flooding new keys | eviction drops only entries that hold no information |
| Clearing a network's failures with a login to the attacker's own account | `Reset` the account key only (documented, not enforced) |
| Learning keys from errors or logs | errors never include keys; the package does not log |

## Assumptions

- **The client address is trustworthy.** `IPKey` takes whatever address
  you pass. If you take it from a header the client controls, an attacker
  chooses their key. Establish the address from your own proxies only.
- **The store is reliable.** `Backoff.Blocked` reports `true` when the
  store fails, so an outage refuses logins rather than allowing unlimited
  guessing. Decide whether that is the right trade-off for you.
- **The clock moves forward.** A clock that jumps back never extends a
  block beyond its delay and never earns tokens; a clock that jumps
  forward ends blocks early.
- **One process or a serializing store.** Across instances without row
  locks, a few concurrent failures can count as one (see the storage
  guide).

## How it fails

- The zero `Bucket` and `Window` refuse everything; the zero `Backoff`
  returns `ErrNoStore` and reports blocked.
- Under a flood of new keys, untracked clients share one overflow limit
  and are likely refused until the flood stops. Tracked clients keep
  their own limits.
- Invalid client addresses all share the key `""`.

## Not covered

- **Distributed attacks below every limit.** A botnet with many networks
  can make a few guesses per network and account. Use a second factor,
  breached-password checks and monitoring of failure rates.
- **Targeted lockout.** Anyone who knows a login name can keep the
  account key blocked, for at most the maximum delay at a time. See the
  login throttling guide for mitigations.
- **Shared addresses.** Users behind one NAT or carrier-grade NAT share a
  network key; one abuser slows all of them.
- **Global in-memory limits across instances.** `Bucket` and `Window`
  are per process; with N instances the effective limit is up to N times
  higher.
- **Timing.** The limiters do not hide whether an account exists; make
  your credential check take the same time either way.
