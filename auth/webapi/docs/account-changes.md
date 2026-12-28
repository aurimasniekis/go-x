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
| `POST /reauth` | user; password hash; two-factor unchanged | 401 `unauthenticated` |
| SSO reauthentication | as `/reauth`, and the identity still linked to that user | redirect with `sso_error=failed` |
| `POST /password` | user; the hash is the one this request wrote; two-factor unchanged | 401 `unauthenticated` |
| `POST /2fa/confirm` | user; password hash; two-factor still on with the confirmed secret | 401 `unauthenticated`, no recovery codes shown |
| `POST /tokens` | the session that asked is still live; user; password hash; two-factor unchanged | 401 `unauthenticated` |
| Linking an SSO identity | before the link and again after it: the session that asked is still live; user; password hash; two-factor unchanged; before the link, with two-factor on, the session has passed a second factor | redirect with `sso_error=failed`; the link this request made is removed |

An SSO sign-in does not compare the password hash: it did not use the password.

"Two-factor unchanged" means that it is as it was when the request was
allowed: off, or on with the same secret.

A hash that differs is not always a new password: a sign-in replaces a hash
whose parameters are out of date. When the request carried the password, it is
verified against the new hash, so two sign-ins at once both work.

A password sign-in does not compare the two-factor secret: with two-factor on,
its session opens nothing before the current second factor. So
`UserByUsername` need not return `TOTPSecret`.

Starting and finishing a link are separate requests. Finishing a link needs the
second factor when the account has it on: a session that has never passed one
is refused before anything is written, also when two-factor was turned on after
the start. It need not be recent, since the start asked for that and signing in
at the provider takes time.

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
two-factor is unchanged. A password hash that changed meanwhile refuses them
too. `POST /2fa/enroll` and `POST /2fa/confirm` turn two-factor on, so their own
writes compare that: when it is on already, they answer 409 `conflict`.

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

## A check inside the write

The check above and the write are two steps. A store that calls the check the
API gives it makes them one. The API puts a
[`ChangeCheck`](../change.go) in the context of each of these writes, of the
[`UserStore`](../user.go), its identity linker or the token manager:

| Request | Write |
| ------- | ----- |
| `POST /password` | `ReplacePasswordHash` |
| `POST /2fa/enroll` | `BeginTOTP` |
| `POST /2fa/confirm` | `EnableTOTP` |
| `POST /2fa/disable` | `DisableTOTP` |
| `POST /2fa/recovery-codes` | `ReplaceRecoveryCodes` |
| `DELETE /identities/{id}` | `UnlinkIdentity` |
| Linking an SSO identity | `LinkIdentity` |
| `POST /tokens` | `token.Manager.Issue`: `Insert` of its store |
| `DELETE /tokens/{id}` | `token.Manager.Revoke`: `Revoke` of its store |

The store gets it with `ChangeCheckFrom(ctx)` and calls it in the transaction
of the write, before it compares or writes anything, with the transaction and
the account as read in it:

```go
// In the write's transaction, with the account locked and read as now
// (the zero User when it is missing or disabled).
if check, ok := webapi.ChangeCheckFrom(ctx); ok {
    if err := check(ctx, tx, now); err != nil {
        return fmt.Errorf("change account: %w", err) // roll back
    }
}
```

The check confirms that the session that asks is still live and that the
account still allows the change. A refusal
([`ErrAccountChanged`](../change.go)) is answered 401 `unauthenticated` and
audited with the reason `account_changed`; a refused link redirects with
`sso_error=failed`. Any other error of the check is answered 500, except for a
link, which is finished by a browser navigation: it redirects with
`sso_error=failed` and is audited as `identity.link` with the reason
`internal_error` (see
[failed callbacks](configuration.md#failed-callbacks)).

Writes no signed-in user asks for carry no check: the rehash at sign-in, the
sign-in steps (`AdvanceTOTPStep`, `UseRecoveryCode`, `CreateFederated`), the
removal of a link the API takes back, the revocation of a token the API refuses
after storing it, and the calls of administrators and the service itself. A
store must let all of these pass.

Support is optional, and the API cannot tell whether a store has it: the check
before the write stays for every store, and so does the check of a token after
it is stored. Prove a user store with
`webapitest.RunChangeCheck`, on the store and on every wrapper around it; it
does not cover a token store, so test that one yourself. A
wrapper that replaces the context, or writes with SQL of its own, loses the
check.

`RunChangeCheck` cannot see which Querier the store passes, nor whether the
check and the write share one transaction: a store that only holds a lock while
the check runs passes too. Add a test with a real `session.Manager` on your
database and the store's own transaction: end the session, and require that the
write is refused and nothing is stored.

### API tokens

The token manager takes a [`token.Store`](../../token/store.go), so wrap the one
you use. In `Insert` and `Revoke`, when the context has a check:

1. begin a transaction;
2. read the account of the token's owner in it, locked (`Revoke` reads the
   token first, with `GetTx`, to learn the owner);
3. call the check with the transaction and that account;
4. write with `InsertTx` or `RevokeTx`, and commit.

Without a check, call `Insert` or `Revoke` of the wrapped store as before: the
API's own revocation of a refused token, administrators and the service must
still pass. The token store must be in the same database as the sessions, and
implement `token.TxStore`. Embed the concrete store type, so that the wrapper
keeps its optional interfaces (`token.Updater`, `token.RevokeReporter` and the
others). The package's `ChangeCheckFrom` example for a token store shows such a
wrapper.

`token.Manager` passes the context of `Issue` and `Revoke` on to more than the
store:

- The function of `token.WithOwnerCheck` runs in `Issue`, before `Insert`.
- The hook of `token.WithAudit` runs after `Insert` and `Revoke`.

Reading there is harmless. A function that writes through a store which calls
the check, this token store or the `UserStore`, would run the check for its own
write, and be refused for another account. Give such a write a context without
it: `webapi.ContextWithChangeCheck(ctx, nil)`.

### The store and its database

- The sessions are read through the transaction, so they must be in the same
  database as the accounts, and their store must implement `session.TxStore`.
  Otherwise every change the check covers fails with an error.
- A store without a database transaction passes a nil Querier, while it holds
  whatever serializes its writes. Never pass nil while holding a database
  transaction: reading the session can wait for the connection the transaction
  holds, and a second connection per request can exhaust the pool.
- A function of `session.WithCheck` runs during the check, and must not write
  to the database or wait for the transaction's connection. With a nil Querier
  the audit hook of `session.WithAudit` runs too, for a refused session.
- SQLite: begin the transaction with `BEGIN IMMEDIATE`, so that the write lock
  is taken before anything is read. A deferred transaction is not enough.
- PostgreSQL and similar: read the account with `SELECT ... FOR UPDATE` first,
  then call the check, then write. A reset must lock the user row first and
  then change the sessions, in one transaction; the opposite order can
  deadlock. At `READ COMMITTED` the change then waits for the row, and reads the
  revoked session afterwards.
- A revocation that does not touch the user row ("sign out everywhere", or
  `RevokeUser` alone) is not ordered by that lock. Either lock the user row
  there too, or let `ByDigestTx` of the session store read with `FOR SHARE`.
- At `REPEATABLE READ` or `SERIALIZABLE`, retry the whole transaction on a
  serialization failure; the check may run again.

A reset leaves no gap when it changes the account and ends the sessions in one
transaction. When it ends the sessions in a second one, a change can still be
stored between the two, unless the check sees the account differ.

## A check inside your own writes

The writes of your own routes can confirm, inside their transaction, that the
session or API token of the request still works.
[`API.Browser`](../principal.go),
[`API.Bearer`](../principal.go) and
[`API.Authenticate`](../authenticate.go) put a
[`CallerCheck`](../caller.go) in the context of every request they find a
principal for, limited sessions included. Call it first in the transaction of
a write:

```go
// In the write's transaction, before anything else.
if check, ok := webapi.CallerCheckFrom(ctx); ok {
    if err := check(ctx, tx); err != nil {
        return fmt.Errorf("save note: %w", err) // roll back
    }
}
```

It returns [`ErrSessionEnded`](../stream.go) when the session or token no
longer works: signed out, revoked, rotated, idle or expired, or for a token
also with a revoked parent. It is not an apperr error, so answer 401
yourself:

```go
if errors.Is(err, webapi.ErrSessionEnded) {
    return apperr.Wrap(apperr.CodeUnauthenticated, err, "sign in required")
}
```

Any other error means that it could not be told; answer 500.

The check looks at the credential only. It does not look at the account
(disabled or deleted), its permissions or the scope of a token: guard the
route with [`API.RequirePermission`](../principal.go), and read in the same
transaction what else the write depends on.

- `ctx` comes from the request. A call of the service itself has no check.
- `q` is the transaction of the write and must not be nil. Sessions and tokens
  are read through it, so they must be in the same database, and their stores
  must implement `session.TxStore` and `token.TxStore`. Otherwise the check
  fails with an error that is not `ErrSessionEnded`.
- A function of `session.WithCheck` or `token.WithOwnerCheck` runs during the
  check, and must not write to that database or wait for the transaction's
  connection.
- SQLite: begin the transaction with `BEGIN IMMEDIATE`. The check does not
  lock the session or token, so with a database that has concurrent writers a
  revocation can commit before the write does.
- A write that ends or rotates the caller's own session makes every later
  check of the same request refuse. A session rotated by another request, for
  example a reauthentication in another tab, refuses too; trying again works.
- For work that goes on after the request's session may end, remove the check
  with `ContextWithCallerCheck(ctx, nil)`.

## Audit events stored with the change

By default the API records an event after what it did, and only logs a failure
to store it: a process that stops in between, or an audit log that fails alone,
leaves a change without an event.
[`WithStrictAudit`](../record.go) closes that gap. It needs `WithRecorder`.
There are three groups of events.

| Group | Events | With `WithStrictAudit` |
| ----- | ------ | ---------------------- |
| State that stays | `password.change`, `mfa.enroll_begin`, `mfa.enable`, `mfa.disable`, `mfa.recovery_codes_regenerate`, `mfa.recovery_code_used`, `identity.link`, `identity.unlink`, `user.signup`, `token.revoke` | The store writes the event in the transaction of the change |
| A secret handed out | `login`, `mfa.verify`, `session.reauth`, `token.issue` | The API records before the client gets the session or token. No store support needed |
| Access that ends | `logout`, `session.revoke`, `session.revoke_others` | Recorded after the write, as without the option |

### Who calls what

For the first group the API puts a
[`ChangeRecord`](../record.go) in the context of the write:

| Request | Write that carries the record |
| ------- | ----------------------------- |
| `POST /password` | `ReplacePasswordHash` |
| `POST /2fa/enroll` | `BeginTOTP` |
| `POST /2fa/confirm` | `EnableTOTP` |
| `POST /2fa/disable` | `DisableTOTP` |
| `POST /2fa/recovery-codes` | `ReplaceRecoveryCodes` |
| A recovery code at `POST /login/2fa` or `POST /reauth` | `UseRecoveryCode` |
| Linking an SSO identity | `LinkIdentity` |
| `DELETE /identities/{id}` | `UnlinkIdentity` |
| First SSO sign-in | `CreateFederated` |
| `DELETE /tokens/{id}` | `token.Manager.Revoke`: `Revoke` of its store |

The store gets it with `ChangeRecordFrom(ctx)` and calls it last in the
transaction, when the write has changed something and only the commit can
still fail:

```go
// In the write's transaction, after the check and the change.
if record, ok := webapi.ChangeRecordFrom(ctx); ok && changed {
    // tx has AfterCommit: *sqlitedb.Tx, or session.NewTxQuerier.
    if err := record(ctx, tx, webapi.Stored{}); err != nil {
        return fmt.Errorf("change account: %w", err) // roll back
    }
}
```

Only `CreateFederated` fills [`Stored`](../record.go), with the ID and username
of the account it made. The API learns that the event is stored from
`AfterCommit`, not from the call, so retries, rollbacks and failed commits are
safe. A store that runs the functions given to it after a rollback, or never,
breaks that: the event is lost or written twice.

Support is optional. With a store that does not call the record, the event of a
change is recorded after it, and a failure is only logged, as without the
option. `webapitest.MemoryStore` supports it. Prove a user store with
`webapitest.RunChangeRecord`, on the store and on every wrapper around it, and
add a test with your database and your sink: fail one commit as busy and
require one event, then fail the sink and require that nothing is stored. A
wrapper of a token store calls the record in `Revoke`, next to the check: see
the `ChangeRecordFrom` example for a token store.

`token.Manager` passes the context on to the hook of `token.WithAudit`. A hook
that writes to a store which calls the record removes it first, with
`webapi.ContextWithChangeRecord(ctx, nil)`.

### One database

The event is written through the transaction of the change, so:

- the audit log must be in the same database as what changes, and the
  recorder's sink must implement `audit.TxSink`. Otherwise every change of a
  store that calls the record fails; this cannot be checked at start-up. The
  log names `audit.ErrTxUnsupported` for a sink without it;
- the sink must write through the Querier it is given. One that opens a
  transaction of its own on the same database waits for the one the change
  holds, and the recorder detaches the context from cancellation, so it can
  wait forever.

Hooks that record on their own, such as `session.WithAudit`, `token.WithAudit`
or those of a user store, write under their own names next to these events. An
application with `WithStrictAudit` does not need them for the same changes.

### What is only known afterwards

Two events are stored before a count exists, and a second event carries it:

- `password.change` is stored with the new hash. `password.change_sessions`
  follows with `sessions_revoked`, or as a failure with the reason
  `session_ended`, `account_changed` or `internal_error`;
- `identity.unlink` is stored with `issuer`. `identity.unlink_sessions` follows
  with `issuer` and `sessions_ended`, or as a failure with `internal_error`.

A failed `password.change_sessions` can mean that every session of the user
was ended, the one that asked included: see
[when a password change cannot finish](#when-a-password-change-cannot-finish).

The second events appear only when the first was stored with the change;
otherwise the single event carries the count, as without the option. A failure
to store a second event is logged and the request succeeds.

A link can be stored and then taken back, because the second check of the
session and the account fails. The log then has `identity.link` as a success,
and after it as a failure with `taken_back: true`, or `link_kept: true` when
the unlink failed.

### A secret handed out, and access that ends

A session or API token leaves the server only in the response, so it is enough
to record before that. When it fails, the API revokes the session (with the
reason `audit_failed`) or token and answers 500, or redirects with
`sso_error=failed`. A failed sign-in leaves a
session the browser already had alone. A second-factor step or a
reauthentication has replaced its session by then, so the user has to sign in
again.

Ending sessions only removes access, so it never waits for the audit log.
`session.revoke` is recorded when the request ended a session: a repeat for an
ended one answers 204 and records nothing. That needs a session store that
implements `session.ReportStore`; with another, every success is recorded.

`DELETE /sessions/{id}` ends the session with `RevokeIDReport` when the store
has it. A store wrapper that embeds a concrete store and overrides `RevokeID`,
for example to add a check or a log, must override `RevokeIDReport` as well, or
the route goes past the override.

A sink's own context error inside a store-written event answers 500, unless the
request's context is done.

### One sign-up event per account

Two first SSO sign-ins can race, and `CreateFederated` then returns the
existing user to one of them. That path calls `webapi.ReportExisting(ctx)`, and
the API records no second `user.signup`. It works with and without
`WithStrictAudit`. A store that does not call it keeps recording one per
request, unless it wrote the event itself. Call it only once the outcome is
certain: a SQL store calls it after its transaction function has returned
without an error, not inside that function, which may be retried. Check the
store with `webapitest.RunExistingReport`.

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

### When the reply to the write is lost

If `ReplacePasswordHash` returns an error other than `ErrAccountChanged`, the
API reads the user again, also when the request was canceled:

- the new hash is stored: the change is done. The request goes on, records it
  and succeeds;
- the old hash is stored: the request fails and no session is ended;
- the user cannot be read, or has another hash: the user's other sessions are
  ended (all of them, the requester's too, if that fails), the failure is
  recorded with the reason `internal_error` and the request fails.

The failure is recorded as `password.change_sessions` when the store confirmed
the change event (the function given to `AfterCommit` ran, or the event was
recorded without a transaction), otherwise as `password.change`. When the reply
of the commit itself was lost it is `password.change`, although the event may be
stored with the change, so the log can show that action both as a success and
as a failure.

The read decides only what is visible to it. It cannot see a commit that lands
after it, for example one still running when the store gave up, or one that a
lagging replica does not show yet: then the old hash is read, the request fails
and no session is ended.

The read and the ending of sessions have 10 seconds each, and so has what
follows a change that was found stored, so a store that waits on its context
does not hold the request for good.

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
  write are separate steps. A store that does not call the
  [check inside the write](#a-check-inside-the-write) does not stop a write
  when the session ends, or the account changes, between them.
  `ReplacePasswordHash` and `EnableTOTP` still refuse when the value they
  compare (the hash, the secret) has changed.
- API tokens are written through the store of the token manager, which is where
  their check inside the write belongs. The revocation of sessions carries no
  check: it only removes access.
- Ending sessions and tokens is still the service's job: the API takes back
  only what was stored or linked while the change happened.
