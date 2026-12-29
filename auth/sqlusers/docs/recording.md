---
title: Recording changes
weight: 25
summary: Save an audit entry, a change feed or an outgoing event in the transaction of every account change.
---

An audit entry written after a change is lost when the process stops between
the two. `WithRecord` calls your function inside the transaction of the change,
so both are saved or neither is.

```go
store := sqlusers.New(db, sqlusers.WithRecord(
    func(ctx context.Context, tx *sqlitedb.Tx, c sqlusers.Recorded) error {
        if err := insertAudit(ctx, tx, actorFrom(ctx), c); err != nil {
            return err // the change is rolled back
        }
        tx.AfterCommit(wakePublisher)
        return nil
    }))
```

`insertAudit`, `actorFrom` and `wakePublisher` are yours. It is an option of
the **store**, and so covers the sign-in API and every `Service` on that store.
A second `Store` on the same tables needs it too. The package
[example](../example_test.go) has a complete program.

## What is recorded

| Method | Called by | Action |
| ------ | --------- | ------ |
| `Service.CreateFirst` | you, or a setup route | `account.created` |
| `Service.Create` | you | `account.created` |
| `Service.Update` | you | `account.updated`, `account.disabled` or `account.enabled` |
| `Service.Delete` | you | `account.deleted` |
| `Service.ResetTwoFactor` | you | `two_factor.reset`; with no second factor `account.sessions_ended`, or `account.access_ended` with `WithEndAccess()` |
| `Service.CreateGroup` | you | `group.created` |
| `Service.UpdateGroup` | you | `group.updated` |
| `Service.ChangeMembers` | you | `group.members_changed` |
| `Service.DeleteGroup` | you | `group.deleted` |
| `Store.CreateFederated` | auth/webapi, first SSO sign-in | `account.created`, with the identity |
| `Store.ReplacePasswordHash` | auth/webapi, own password change | `account.password_changed` |
| `Store.ReplacePasswordHash` | auth/webapi, rehash at sign-in | `account.password_rehashed` |
| `Store.BeginTOTP` | auth/webapi, two-factor enrolment | `two_factor.started` |
| `Store.EnableTOTP` | auth/webapi | `two_factor.enabled` |
| `Store.DisableTOTP` | auth/webapi, or you | `two_factor.disabled` |
| `Store.ReplaceRecoveryCodes` | auth/webapi | `recovery_codes.replaced` |
| `Store.UseRecoveryCode` | auth/webapi, second factor | `recovery_codes.used` |
| `Store.LinkIdentity` | auth/webapi | `identity.linked` |
| `Store.UnlinkIdentity` | auth/webapi, or you | `identity.unlinked` |
| `Store.MarkEmailVerified` | you | `account.email_verified` |
| `Store.AdvanceTOTPStep` | auth/webapi, every TOTP code | **not recorded**: it only remembers the last code used |

One call of a method records once. Creating an account in groups, or changing
its groups through `Service.Update`, is one account record; its `Groups` field
shows the result. An account created with `NewAccount.Disabled` is one
`account.created` record with `Account.Disabled` true: there is no
`account.disabled` record and `AccessEnded` is false, since it never had access. A call that changes nothing, such as linking a linked
identity or an update with the stored values, records nothing, and neither does
a refused call, including an account change that auth/webapi's
[check](wiring.md) refuses.

Sessions, API tokens and OAuth grants belong to their own modules. Ending them
is part of the account change above and is not recorded separately:
`Recorded.AccessEnded` is true when all of them were ended (a disable, an
enable, a delete, `Change.EndAccess` or `WithEndAccess()`), and false when at
most the sessions were. A `ResetTwoFactor` on an account without a second
factor is a write too: it records `account.sessions_ended`, or
`account.access_ended` with `WithEndAccess()`, and the account keeps its
version. Changes made to the tables by hand, or through your own SQL, are not seen.

## WithRecord or auth/webapi's strict audit

auth/webapi records audit events of its own requests. With
[`webapi.WithStrictAudit`](../../webapi/docs/account-changes.md) the `Store`
stores such an event in the transaction of the change, after the `WithRecord`
functions, so a failure of either rolls everything back. There is nothing to
configure on the store.

| Use | For |
| --- | --- |
| `webapi.WithStrictAudit` | The sign-in API's events, with their action names, request details and actor, in the audit log of `webapi.WithRecorder` |
| `WithRecord` | Every write of this module, also those of a `Service`, command line tools and jobs, in your own tables |

Strict audit covers the password change, the two-factor writes, a used recovery
code, linking and unlinking an identity and an SSO sign-up. Writes of a
`Service`, `MarkEmailVerified` and a rehash at sign-in have no such event. A
`Service` change that must be audited needs `WithRecord`.

When first SSO sign-ins of one person race, one of them creates the account and
the others get it. There is one account, one `account.created` for your
function and one `user.signup` in the audit log, with or without strict audit:
for the others the `Store` calls
[`webapi.ReportExisting`](../../webapi/docs/account-changes.md). A wrapper
around the `Store` must pass the context on for this too; check it with
`webapitest.RunExistingReport`.

Using both gives two entries under different names for one change, such as
`account.password_changed` from your function and `password.change` from
auth/webapi. An application that wants one entry can skip, in its `WithRecord`
function, the calls made for a request of the sign-in API: there
`webapi.ChangeRecordFrom(ctx)` reports true.

The audit log of auth/webapi must be in the same database as the accounts, and
its sink must implement `audit.TxSink`. Otherwise every such change fails. A
wrapper around the `Store` must pass the context on; check it with
`webapitest.RunChangeRecord`.

## Who made the change

The function gets the context the caller gave the method. Read the actor from
whatever your application put there:

- in a request behind `api.Browser()` or `api.Bearer()`,
  `webapi.PrincipalFrom(ctx)`, or `audit.ActorFrom(ctx)` for a full session or a
  token;
- your own value, for command line tools and jobs.

A sign-in has no principal yet: for an SSO sign-up, and for a rehash at
sign-in, the person acting is the account in `c.Account`. A limited session,
with the second factor still missing, has a principal and no audit actor.

## What the record holds

`Recorded` has the action, the `Account` or `Group` after the change (before it
for a delete), `PasswordChanged`, `AccessEnded`, `RevokedTokens`, the linked
or unlinked identity, and the account IDs a group gained or lost. It never holds a password, a password hash,
a TOTP secret or a recovery code, so it can be logged or marshaled. It holds
personal data: names, the e-mail address and the SSO subject.

`RevokedTokens` is the number of API tokens the write revoked through
`WithTokens`, as `TokenRevoker.RevokeOwnerTx` reports it. It is 0 without
that option, when there was nothing to revoke and for a write that did not end
access. auth/token counts every token not revoked before, expired ones
included. When the transaction runs again, it is the count of the last run.
Tokens that a `WithRevoke` function ends are not counted.

## Rules for the function

- It runs after the change, the rules of the `Service`, the revocation of
  sessions and tokens and the functions of `WithRevoke`. Only auth/webapi's
  [strict audit](#withrecord-or-authwebapis-strict-audit) event is stored after
  it.
- An error rolls everything back and reaches the caller, wrapped. In
  auth/webapi routes the request fails. A rehash at sign-in is the exception:
  the old hash stays, a warning is logged and the sign-in goes on.
- Use `tx` for your own tables, and `tx.AfterCommit` for anything outside the
  database, such as sending an event. To deliver events reliably, insert them
  with `tx` and publish them from there, for example with
  [outbox](../../../outbox/README.md).
- Do not write the module's tables, and do not call the `Store`, the `Service`
  or `db.Tx`: they wait for the transaction you are in. The one exception is
  [`Service.GetTx`](#reading-an-account-in-the-transaction) with `tx`.
- It can run again when the database is busy.

## Reading an account in the transaction

`Service.GetTx(ctx, tx, id)` is `Get` inside a transaction: it sees what the
transaction has written and not yet committed, and it never begins or ends one.
Use it in the functions of `WithRecord`, `WithConfirm` and `WithRevoke`, or
in a transaction of your own on the same database, to read an account next to
your own tables.

```go
var users *sqlusers.Service // set by NewService, after the store
store := sqlusers.New(db, sqlusers.WithRecord(
    func(ctx context.Context, tx *sqlitedb.Tx, c sqlusers.Recorded) error {
        p, ok := webapi.PrincipalFrom(ctx)
        if !ok {
            return insertAudit(ctx, tx, "system", c)
        }
        actor, err := users.GetTx(ctx, tx, p.UserID)
        if err != nil {
            return err
        }
        return insertAudit(ctx, tx, actor.Username, c)
    }))
```

A disabled account is returned with its roles, in `Roles` and
`EffectiveRoles`, although they grant nothing: a permission check must look at
`Disabled` first. Like `Get`, `GetTx` asks nothing of the caller.

## Rehash or password change

auth/webapi replaces a hash with old Argon2id parameters when the user signs
in, through the same method as a password change. The store does not see the
password, so it compares the two hashes: other parameters or lengths mean
`account.password_rehashed` with `PasswordChanged` false, the same ones
`account.password_changed`. auth/webapi rehashes before it lets a user change
the password, so its changes keep the parameters. If you call
`Store.ReplacePasswordHash` yourself to set a new password over a hash with old
parameters, it is recorded as a rehash; set passwords with `Service.Update`.
