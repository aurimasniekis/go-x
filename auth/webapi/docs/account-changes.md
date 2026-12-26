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
read that fails revokes too, and the request fails with the error.

## What is checked again

| Path | Checked after storing | Refusal |
| ---- | --------------------- | ------- |
| `POST /login` | user exists and is enabled; password hash; two-factor not reset, enrolled again or turned on | 401 `invalid_credentials`, counted by the throttle like a wrong password |
| SSO sign-in | user exists and is enabled; identity still linked to that user; with `WithSSOSecondFactor`, two-factor as above | redirect with `sso_error=failed` |
| `POST /login/2fa` | user; password hash; two-factor not reset or enrolled again | 401 `unauthenticated` |
| `POST /reauth` | user; password hash; two-factor not reset or enrolled again | 401 `unauthenticated` |
| SSO reauthentication | as `/reauth`, and the identity still linked to that user | redirect with `sso_error=failed` |
| `POST /password` | user; the hash is the one this request wrote; two-factor not reset or enrolled again | 401 `unauthenticated` |
| `POST /2fa/confirm` | user; password hash; two-factor still on with the confirmed secret | 401 `unauthenticated`, no recovery codes shown |
| `POST /tokens` | the session that asked is still live; user; password hash; two-factor not reset or enrolled again | 401 `unauthenticated` |

An SSO sign-in does not compare the password hash: it did not use the password.

A hash that differs is not always a new password: a sign-in replaces a hash
whose parameters are out of date. When the request carried the password, it is
verified against the new hash, so two sign-ins at once both work.

A refusal is audited with the reason `account_changed`. A change of a session
revokes the old session before it stores the new one, so a refusal there signs
the browser out.

## What the service must do

- Change the account first (password hash, two-factor, disabled or deleted),
  then end the user's sessions with `session.Manager.RevokeUser`, then revoke
  their API tokens. A request that reads the account before the change is then
  either refused or has its session ended by your call.
- Make [`UserStore`](../user.go) lookups show a committed change at once: no
  cache that outlives it and no lagging replica.
- Return the same `PasswordHash`, `TOTPEnabled` and `TOTPSecret` from
  `UserByUsername`, `UserByIdentity` and `UserByID`.
- Give `ErrNotFound` from `UserByID` for a disabled user.

## Limits

- Requests without the password (`/login/2fa`, `/reauth` with only a code or
  through SSO, `/2fa/confirm`, `/tokens`) compare with the account as it was
  read when the request arrived.
- For a change of a session by one of those, `/tokens` excepted, one order is
  not seen: your account change is
  committed before the request arrives, and your `RevokeUser` runs exactly
  between the removal of the old session and the storing of the new one. The
  new session then survives, unless the account is disabled or deleted. To
  close this, call `RevokeUser` a second time after requests that were in
  flight have finished.
- A hash replaced by another sign-in's rehash, in the middle of a request that
  did not carry the password, refuses that request. Signing in again works.
- Ending sessions and tokens is still the service's job: the API takes back
  only what was stored while the change happened.
