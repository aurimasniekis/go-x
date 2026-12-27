---
title: Changes during a sign-in
weight: 25
summary: What the API guarantees when a password reset, disable or delete races with a sign-in, and what the service must do.
---

Checking a password and storing the session are separate steps. An
administrator can reset the password in between and end every session before
the new one exists. The API therefore reads the account again after it stores a
session or an API token, and before the client gets it. When the account no
longer matches, the session or token is revoked and the request is refused. A
read that fails revokes too, and the request fails with the error. This holds
when the service commits the account change before it ends the sessions: see
[what the service must do](#what-the-service-must-do).

## What is checked again

| Path | Checked after storing | Refusal |
| ---- | --------------------- | ------- |
| `POST /login` | user exists and is enabled; password hash; two-factor not reset or turned on | 401 `invalid_credentials`, counted by the throttle like a wrong password |
| SSO sign-in | user exists and is enabled; identity still linked to that user; with `WithSSOSecondFactor`, two-factor as above | redirect with `sso_error=failed` |
| `POST /login/2fa` | user; password hash; two-factor not reset or enrolled again | 401 `unauthenticated` |
| `POST /reauth` | user; password hash; two-factor not reset or enrolled again | 401 `unauthenticated` |
| SSO reauthentication | as `/reauth`, and the identity still linked to that user | redirect with `sso_error=failed` |
| `POST /password` | user; the hash is the one this request wrote; two-factor not reset or enrolled again | 401 `unauthenticated` |
| `POST /2fa/confirm` | user; password hash; two-factor still on with the confirmed secret | 401 `unauthenticated`, no recovery codes shown |
| `POST /tokens` | the session that asked is still live; user; password hash; two-factor not reset or enrolled again | 401 `unauthenticated` |
| Linking an SSO identity | before the link and again after it: the session that asked is still live; user; password hash; two-factor not reset or enrolled again | redirect with `sso_error=failed`; the link this request made is removed |

An SSO sign-in does not compare the password hash: it did not use the password.

A hash that differs is not always a new password: a sign-in replaces a hash
whose parameters are out of date. When the request carried the password, it is
verified against the new hash, so two sign-ins at once both work.

A password sign-in does not compare the two-factor secret: with two-factor on,
its session opens nothing before the current second factor. So
`UserByUsername` need not return `TOTPSecret`.

A link outlives the sessions that a password reset ends, so it is checked
twice. When the second check fails, the API unlinks the identity, unless the
user already had it, and ends the sessions that signed in through its issuer.
If the store cannot unlink it (for example `ErrLastSignInMethod`), the
failure is logged and the audit event carries `link_kept`.

A refusal is audited with the reason `account_changed`. A refused sign-in
leaves a session the browser already had alone. A change of a session replaces
it with a new one, so a refusal there signs the browser out.

`session.Manager.Rotate` can refuse too, when the session ended or was rotated
by another request in the meantime. The API answers the same way (401
`unauthenticated`, or the SSO redirect) and audits the failure with the reason
`session_ended`.

## Before a change is stored

A request may take a while, for example to send its body. These requests
therefore check the session and the account again directly before they write:
the session that asked is still live, the user exists and is enabled, and
two-factor was not reset or enrolled again. A password hash that changed
meanwhile refuses them too.

| Path | Refusal is audited as |
| ---- | --------------------- |
| `POST /password` | `password.change` |
| `POST /2fa/enroll` | `mfa.enroll_begin` |
| `POST /2fa/confirm` | `mfa.enroll_confirm` |
| `POST /2fa/disable` | `mfa.disable` |
| `POST /2fa/recovery-codes` | `mfa.recovery_codes_regenerate` |
| `DELETE /identities/{id}` | `identity.unlink` |
| `DELETE /tokens/{id}` | `token.revoke` |
| `DELETE /sessions/{id}` | `session.revoke` |
| `POST /logout/others` | `session.revoke_others` |

The refusal is 401 `unauthenticated` with the reason `account_changed`, also
when only the session ended, and nothing is stored. A read that fails refuses
the request with the error. `POST /password` leaves the comparison of the hash
to `ReplacePasswordHash`: a hash that changed meanwhile answers 409
`conflict`.

## When a password change cannot finish

`POST /password` writes the new hash, ends the other sessions and rotates the
requester's. If ending or rotating fails once the hash is written, for whatever
reason, the API ends **all** sessions of the user, the requester's included,
also when the request was canceled: neither the old token nor one that someone
else who holds it rotated it into may stay signed in across the change. The
request still fails with its own error, although the new password is in place,
so the user signs in again with it. If ending the sessions fails as well, only
the log says so; end them yourself. API tokens are not touched.

`POST /2fa/confirm` turns two-factor on before it rotates the session. A
refusal there leaves it on, with the requester's secret and with recovery codes
nobody has seen: the audit trail has `mfa.enable` (success) and
`mfa.enable_session` (failure). When you reset the password of an account
that may be in someone else's hands, reset its two-factor too, and check its linked
identities: a password reset does not remove them.

## What the service must do

- **Commit** the account change (password hash, two-factor, disabled or
  deleted) first, then end the user's sessions with
  `session.Manager.RevokeUser`, then revoke their API tokens. A request that
  reads the account before the change is then either refused or has its session
  ended by your call.
- One transaction for both is enough only when the sessions are in the same
  database as the accounts and its writers are serialized (SQLite with
  `BEGIN IMMEDIATE`): the new session then cannot be stored until the change
  is committed. Otherwise, for example with PostgreSQL at `READ COMMITTED` or
  with sessions in another store, a sign-in can store its session, still read
  the old account and survive the commit. Call `RevokeUser` again after the
  commit, and revoke API tokens after that.
- Make [`UserStore`](../user.go) lookups show a committed change at once: no
  cache that outlives it and no lagging replica.
- Return the same `PasswordHash` and `TOTPEnabled` from `UserByUsername`,
  `UserByIdentity` and `UserByID`, and `TOTPSecret` from `UserByID`.
- Give `ErrNotFound` from `UserByID` for a disabled user.

## Upgrading

No exported API changes, but the API now relies on the rules above:

- Run `webapitest.Run` against your store again: it checks that the lookups
  agree on the two-factor state.
- A disabled user who still has a password now gets 401 `invalid_credentials`
  at sign-in: `UserByID` answers `ErrNotFound` for them.
- A store whose `UserByID` leaves out `PasswordHash` or `TOTPEnabled`, or
  disagrees with the other lookups, refuses sign-ins.

## Limits

- Requests without the password (`/login/2fa`, `/reauth` with only a code or
  through SSO, `/2fa/confirm`, `/tokens`, linking an identity) compare with
  the account as it was read when the request arrived.
- A change of a session (`/login/2fa`, `/reauth`, SSO reauthentication,
  `/2fa/confirm`, `/password`) stores the new session and then revokes the old
  one, as [auth/session](../../session)'s `Rotate` does it. Ending all the
  user's sessions with `session.Manager.RevokeUser` at the same time ends the
  new session too: the request is refused, or the session in the cookie it gets
  is already revoked. What is left is the narrow gap that auth/session documents
  for databases whose revocation can miss a session inserted while it runs, such
  as PostgreSQL at `READ COMMITTED` (SQLite and `MemoryStore` do not have it).
  `RevokeUser` asks the store twice, so only a session rotated once during the
  first statement and again during the second stays live. The auth/session
  storage guide shows how to close that with a per-user lock.
- A hash replaced by another sign-in's rehash, in the middle of a request that
  did not carry the password, refuses that request. Trying again works.
- The check [before a change is stored](#before-a-change-is-stored) and the
  write are separate steps, and `UserStore` cannot make them one transaction. A
  session that ends, or an account that changes, in the short moment between
  them does not stop that write. `ReplacePasswordHash` and `EnableTOTP` still
  refuse when the value they compare (the hash, the secret) has changed.
- Ending sessions and tokens is still the service's job: the API takes back
  only what was stored or linked while the change happened.
