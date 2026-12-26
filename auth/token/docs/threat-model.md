---
title: Threat model
weight: 40
summary: "What the token module defends against, what it leaves to the application, and the reasoning behind its defaults."
---

This page lists the threats the module is designed for, how it handles
each, and what remains the application's job.

## Assets

- **Raw tokens**: bearer credentials; whoever holds one acts as its owner
  within its scope.
- **The token table**: digests and metadata; also an audit trail.
- **HMAC keys**, when used.

## Threats and mitigations

| Threat | Mitigation | Left to the application |
| ------ | ---------- | ----------------------- |
| Guessing a token | 256 random bits from `crypto/rand` | Rate-limit failed authentications per client |
| Database leak | Only digests are stored; keyed digests with `NewHMAC` | Keep the HMAC key outside the database |
| Database write access | With `NewHMAC`, an attacker cannot forge a digest for a token they invent; not so for formats accepted with `WithLegacyFormat`, which use their own digests | Protect the database; retire old formats |
| Token leaked in code, logs or chat | Distinctive prefix for secret scanners; expiry by default; revocation; `Format.Redact` | Register the prefix with your scanners; never log `Authorization` headers |
| Public identifier seen by others | It is no part of the secret: the 256 random bits are separate, and a record found by identifier authenticates nobody | Check the caller's rights before showing or revoking a record found by identifier |
| Stolen token used elsewhere | Optional source CIDRs; last use and address recorded | Pass the real client address; show last use to owners |
| Learning why a token failed | One unwrapped `ErrInvalid` for every refusal | Return one response for all of them |
| Garbage or huge input | Length and alphabet check before any hashing or lookup (for legacy formats, the application's `Check`) | Limit header sizes |
| Long-lived credentials | Max 366 days, default 30; "never expires" off by default | Remind owners before expiry |
| Child token escalating | Children cannot change owner, outlive or widen the parent's CIDRs; revoked with it; children keep the parent's scope unless `WithScopeCheck` (narrowing rule) or `WithAnyChildScope` (explicit opt-out) is set | Write the narrowing rule for your scope model |
| Disabled user's tokens | `WithOwnerCheck` refuses them at every use | Implement the check |
| Long-lived connection outliving its token | `ValidateID` repeats the revocation, expiry, ancestor and owner checks by ID | Recheck at an interval; pass only IDs from trusted records |
| Secrets in errors and events | Errors and audit events never contain tokens, digests or keys | Treat `Event.Err` (your callbacks' errors) with care |

## Timing

Lookups go by digest through a database index. Timing differences in that
lookup reveal at most something about the digest of the attacker's own
input, which does not help forge a valid token: finding a stored digest
still means finding a 256-bit preimage. The checks after the lookup
(revocation, expiry, CIDRs) are on data the attacker cannot choose, and
all end in the same error. No step compares secret values byte by byte,
so no constant-time comparison is needed beyond what HMAC computes.

The audit hook runs synchronously; a slow hook adds the same delay to
every outcome only if it is equally slow for all of them. Keep it cheap.

## What the module does not do

- **Transport**: tokens must only travel over TLS.
- **Rate limiting** of failed attempts and of issuance.
- **Permissions**: the module stores a scope but does not interpret it,
  except through `WithScopeCheck`. Re-check the owner's current rights
  when using a scope if they can shrink.
- **Display**: show the raw token once, then only the hint
  (`acme_at_...Xy4Q`).
- **Cleanup**: deleting old records is a job for the application.
