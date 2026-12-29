---
title: Wiring
weight: 10
summary: Connect the store and the service to auth/webapi, auth/rbac, sessions, tokens and OAuth.
---

The package [example](../example_test.go) is a complete program. This page
lists what to connect and why.

## One database

Accounts, sessions, API tokens and OAuth grants must live in the same database
file: the `Service` revokes access in the transaction that changes the
account, so either both happen or neither does. Install
[auth/sqlstore](../../sqlstore/README.md) and this module on the same
`*sqlitedb.DB`, and give the managers the sqlstore stores.

This also holds for a `Store` used with auth/webapi but without a `Service`:
the `Store` reads the session in the transaction of an account change (see
[changes a signed-in user asks for](#changes-a-signed-in-user-asks-for)).

**Upgrading from 0.2.0 or older:** if you use the `Store` without a `Service`
and keep the sessions in another database, move them into the database of the
accounts, in a session store that implements `session.TxStore`, before you
upgrade. Otherwise every change in that list fails and stores nothing, with a
500 (or with a 401 when the database of the accounts has a sessions table of
its own, which the sessions are not in).

## The store

```go
store := sqlusers.New(db,
    sqlusers.WithDomain("app"),          // optional, default rbac.Global
    sqlusers.WithDefaultRole("viewer"),  // optional, for SSO sign-ups
)
engine, err := rbac.New(ctx, rbacPolicy, store)
```

`store` is `webapi.Config.Users`. With no `WithDomain` the grants are
global, so they apply in whatever `webapi.Config.Domain` you use.

## The service

| Option | Needed | What it does |
| ------ | ------ | ------------ |
| `WithSessions(sessions)` | always | ends sessions |
| `WithConfirm(f)` | with auth/oauth, or rules of your own | can refuse any write, inside its transaction |
| `WithRBAC(engine)` | always | reloads grants after a change |
| `WithTokens(tokens)` | with API tokens | revokes the tokens of a disabled, enabled or deleted account, and on request |
| `WithHasher(hasher)` | with passwords | hashes new passwords; use the one webapi verifies with |
| `WithRevoke(f)` | with auth/oauth | ends anything else |
| `Policy.Managers` | not an option | roles that may write besides `Admin`, see [Roles and groups](roles-and-groups.md) |
| `WithCaller(f)` | with auth/oauth routes, or any other sign-in than auth/webapi | finds the caller when it is not a `webapi.Principal` |

`Policy.Default` and `Policy.Domain` must equal the store's
`WithDefaultRole` and `WithDomain`; `NewService` refuses a mismatch. It also
refuses a default role that is the administrator role. A `Store` used without
a `Service` cannot check that, so never pass the administrator role to
`WithDefaultRole`.

With [auth/oauth](../../oauth/README.md), revoke the grants of the account:

```go
sqlusers.WithRevoke(func(ctx context.Context, tx *sqlitedb.Tx, userID, reason string) error {
    _, err := oauthServer.RevokeGrantsTx(ctx, tx, oauth.GrantSelector{UserID: userID}, reason)
    return err
})
```

To save an audit entry or an event with every change, give the **store**
`WithRecord`: see [Recording changes](recording.md). For the sign-in API's own
audit events to be stored with the change, pass `webapi.WithRecorder` and
`webapi.WithStrictAudit` to `webapi.New`. The `Store` needs no setting, but
that audit log must be in the same database, with a sink that implements
`audit.TxSink`.

### OAuth routes need WithCaller

A request authenticated with an auth/oauth access token has no
`webapi.Principal`. Without `WithCaller` the `Service` takes it for a
**system call** and skips the administrator check. If such a route reaches the
`Service` (an MCP tool that manages users, for example), give it a caller that
knows both kinds, where `grantKey` is the key under which your middleware
stores what `oauthServer.Authenticate` returned:

```go
sqlusers.WithCaller(func(ctx context.Context) (string, bool) {
    if g, ok := ctx.Value(grantKey{}).(*oauth.Grant[Scope]); ok {
        return g.UserID, true
    }
    p, ok := webapi.PrincipalFrom(ctx)
    if ok && p.Limited { // second factor still missing
        return "", true
    }
    return p.UserID, ok
})
```

`Scope` is the type argument of your `oauth.Server`. Check the scopes of the
grant in your middleware, as for any other route.

The `Service` cannot confirm an access token of auth/oauth by itself. Read the
grant in the transaction of the write, so that nothing is stored for a grant
that was revoked while the request ran:

```go
grants := sqlstore.OAuth[Scope](db)

sqlusers.WithConfirm(func(ctx context.Context, tx *sqlitedb.Tx, _ sqlusers.Write) error {
    g, ok := ctx.Value(grantKey{}).(*oauth.Grant[Scope])
    if !ok {
        return nil
    }
    now, err := grants.GrantTx(ctx, tx, g.ID)
    if errors.Is(err, oauth.ErrNotFound) || (err == nil && !now.Active(time.Now())) {
        return apperr.New(apperr.CodeUnauthenticated, "invalid or expired token")
    }
    return err
})
```

This sees every revocation, because each way to revoke an OAuth token ends its
grant. It does not see an access token that only expired during the request.

## The request's session or token

For a request that auth/webapi authenticated (`Browser`, `Bearer` or
`Authenticate`), every write of the `Service`, `CreateFirst` included, first
reads the session or API token again, in the transaction of the write. When it
has ended (sign-out, revocation, expiry, a rotated session) nothing is stored
and the error is `webapi.ErrSessionEnded` with the code `unauthenticated`
(401). There is nothing to configure. See
[`webapi.CallerCheck`](../../webapi/docs/account-changes.md).

Some refusals come before the transaction, and so before this check and before
`WithConfirm`: `ErrNotAdmin` for `Create`, or for `Update` with a password; a
password the hasher refuses; and, for `CreateFirst`, `ErrUsersExist` and a
disabled account (`ErrInvalidOption`). Nothing is stored then either.

A refusal is not passed to `WithRecord` or to the audit hooks of the sessions
and tokens. A route that wants an audit entry writes it after the call, when
`errors.Is(err, webapi.ErrSessionEnded)`.

## Rules of your own

`WithConfirm` adds a function that runs right after that check, in every write,
before anything is read or changed. It can only refuse.

The `Service` does not look at the scope of an API token. Guard the route with
`api.RequirePermission`; for a second line of defence, ask again in the write:

```go
sqlusers.WithConfirm(func(ctx context.Context, _ *sqlitedb.Tx, w sqlusers.Write) error {
    if p, ok := webapi.PrincipalFrom(ctx); ok && !w.ProfileOnly && !p.Can(manageUsers) {
        return apperr.New(apperr.CodeForbidden, "you do not have permission for this")
    }
    return nil
})
```

A function that refuses system calls (`!w.HasCaller`) must let
`sqlusers.OpCreateFirst` through, or there is no way to make the first
account.

## Upgrading from 0.2.1 or older

No exported API is removed, but behaviour changes:

1. A write whose session or API token ended during the request is refused with
   401.
2. **Two writes in one request:** when the first ends the caller's own session
   (their own password or two-factor reset), the second is refused. Make both
   changes in one `Update`, or do the other write first.
3. A session rotated by another request, for example a reauthentication in a
   second tab, refuses the write too. Trying again works.
4. Work that goes on with the request's context after the session ends is
   refused. Give it a context without the request's values, or
   `webapi.ContextWithCallerCheck(ctx, nil)`.
5. **Sessions or API tokens in another database** than the accounts: every
   write of such a caller now fails, with a 500, or with a 401 when the
   database of the accounts has a table of its own that they are not in. See
   [one database](#one-database).
6. The functions of `session.WithCheck` and `token.WithOwnerCheck` now also
   run inside the write. They must not write to that database.
7. `ResetTwoFactor` ends the sessions also when there is no second factor to
   reset, and records `account.sessions_ended`. A `WithRecord` function that
   refuses unknown actions has to accept it, and a script that calls it for
   every account now signs everyone out.

## Routes

The module has no HTTP handlers: write yours and guard them.

- A context **without** a principal is a system call (setup, command line).
  A request that skipped your authentication middleware looks the same, so
  put `api.Browser()` or `api.Authenticate()` and `api.RequirePermission`
  in front of every route that reaches the `Service`.
- Every write confirms the [session or token](#the-requests-session-or-token)
  of the request and checks in the database that the caller is still an
  enabled administrator or manager. It does not look at the scope of an API
  token: a token of an administrator passes, so guard with
  `RequirePermission`, which does.
- An `Update` that sets only `DisplayName` or `Email` is left to you, so that
  users can edit their profile. Check there that the account is their own, or
  that they may manage users. With `Policy.Managers`, the `Service` itself
  refuses such an update of another account that is an administrator unless the
  caller is one.
- Reads (`Get`, `GetTx`, `List`, `Group`, `Groups`, `HasUsers`) are not checked.
- Send `Account.Version` as the version of the form, and pass it back.

## The first account

`CreateFirst` works only while no account exists and asks no role of the
caller. Whoever reaches it first becomes the administrator, so protect the
setup route, for example with a setup code or by creating the account from
the command line. Until it exists, SSO sign-ups are refused. The first account
cannot be created disabled.

## Accounts that start disabled

To prepare an account before its owner may use it, set `NewAccount.Disabled`
in `Create`. It is stored disabled in the same statement, so it can never sign
in in between, and its roles grant nothing. Enable it with `Update`:

```go
a, err := users.Create(ctx, sqlusers.NewAccount{Username: "bob", Password: pw, Disabled: true})
// ... later
enable := false
a, err = users.Update(ctx, a.ID, sqlusers.Change{Disabled: &enable}, a.Version)
```

The rules of `Create` apply as for an enabled account.

## SSO and e-mail

A first SSO sign-in that the `webapi.WithJIT` rules allow creates an account
with the store's default role. A name longer than 200 characters is cut. A disabled account cannot sign in this way,
and no new account takes its place.

An e-mail address on an account is **not unique**, and nothing finds an
account by it. It is unverified until `Account.EmailVerifiedAt` is set:

- an SSO sign-up sets it, because the address is stored only when the provider
  says it verified it;
- an app sets it with `Store.MarkEmailVerified`, **only after** the person
  proved the address is theirs. It takes the address that was proved and
  returns `ErrEmailChanged` when the account has another one by now, so a link
  sent to an old address cannot verify a new one;
- every change of the address resets it, and an address typed by an
  administrator starts unverified.

The module sends no e-mail. Check that `EmailVerifiedAt` is not zero before you
send a password link, and restrict who may change the address.

## Disabling

A disabled account does not exist for the sign-in lookups, and its sessions,
tokens and OAuth grants are revoked, in the transaction that disables it.
Enabling the account revokes everything again, in the same way, so
`WithRevoke` runs on disable, on enable and on delete.

A new password and `ResetTwoFactor` end the sessions only. API tokens and
OAuth grants stay, so that an ordinary reset does not break the user's
scripts. To end them too, ask for it in the call:

```go
users.Update(ctx, id, sqlusers.Change{Password: &pw, EndAccess: true}, version)
users.ResetTwoFactor(ctx, id, sqlusers.WithEndAccess())
```

Either revokes the sessions and the API tokens and runs `WithRevoke`, in the
transaction of the change. The reason your function gets is the one the
sessions get:

| Call | Reason |
| ---- | ------ |
| disable, enable, delete | `account_disabled`, `account_enabled`, `account_deleted` |
| `Change.EndAccess` | `password_changed` |
| `WithEndAccess()` | `two_factor_reset` |

The last two are new for `WithRevoke`: a function that switches on the reason
has to accept them. An update that also disables or enables the account
gives the reason of that. `Change.EndAccess` without a password is refused with
`ErrPasswordRequired` and nothing is written. `WithEndAccess()` ends access
also when the account has no second factor to reset.

## Changes a signed-in user asks for

auth/webapi puts a `webapi.ChangeCheck` in the context of these writes, and the
`Store` calls it first, inside the transaction of the write:

- a password change (`ReplacePasswordHash`);
- two-factor enrolment, confirmation, removal and new recovery codes
  (`BeginTOTP`, `EnableTOTP`, `DisableTOTP`, `ReplaceRecoveryCodes`);
- linking and unlinking an SSO identity (`LinkIdentity`,
  `UnlinkIdentity`).

The check reads the session through that transaction and compares the account
with the one the request relied on. When the session has ended or the account
has changed, for example by `ResetTwoFactor`, a new password, a disable or a
delete, nothing is stored or [recorded](recording.md) and the answer is 401.
There is nothing to configure.

A store of your own that wraps this one keeps the check as long as it passes
the context on. Run `webapitest.RunChangeCheck` on the wrapper to verify it. A
call of your own, whose context has no check, writes as before.

## Changes during a sign-in

A sign-in checks the account and stores a session in two steps, and an
administrator can change the account in between. This module requires
[auth/webapi](../../webapi/README.md) v0.6.0 and
[auth/session](../../session/README.md) v0.7.0, or later. That auth/webapi
reads the account again after it stores a session or an API token, and
revokes it and refuses the request when the account no longer matches: see
[what is checked on each path](../../webapi/docs/account-changes.md). So a
sign-in with the old password that races with a password reset leaves no
working session, and you do not have to disable and enable the account for
that. An SSO sign-in does not use the password, so a reset does not refuse
it.

The `Service` does what auth/webapi asks of a service. It changes the account
and revokes in one `BEGIN IMMEDIATE` transaction, in the database that holds
the sessions, so a session is stored either before the transaction, which
ends it, or after it, and then it is checked against the changed account. The
`Store` lookups read the database, so they show a committed change at once.
The one difference is the API tokens: auth/webapi says to revoke them after
every such change, and the `Service` does so on disable, enable and delete
(with `WithTokens`), but on a new password or a two-factor reset only with
`Change.EndAccess` or `WithEndAccess()`. A racing `POST /tokens` is refused
either way; without them, tokens made earlier keep working.

This does **not** cover:

- **Your own sign-in code**, or an application that still builds with
  auth/webapi older than v0.4.1 (possible with auth/sqlusers v0.1.0). A
  sign-in that checked the old password just before the change can store a
  session just after it, and that session works. Read the account again after
  storing, as auth/webapi does, or disable and enable the account after you
  reset the password of one you believe is in someone else's hands.
- **Anything else in flight while you disable or end access**, such as an
  OAuth consent: it can still store a grant. A session or an API token stored
  that way does not work while the account is disabled, and enabling the
  account revokes everything again. `EndAccess` and `WithEndAccess()` revoke
  once.
- **A two-factor reset that had nothing to reset.** It ends the sessions but
  does not change the account, so a sign-in in flight with the current password is not refused.
  Set a new password if the password may be known.

## Recovering a compromised account

1. Disable it. This ends its sessions, tokens and grants.
2. Look at `Store.Identities` and remove any SSO identity that is not the
   owner's with `Store.UnlinkIdentity`. `Account` does not show identities,
   and a linked one signs in whatever the password is. The last identity of an
   account without a password can only be removed after setting one.
3. Set a new password, check the e-mail address, and call `ResetTwoFactor`,
   because the second factor may be the intruder's.
4. Enable it. This revokes its sessions, tokens and grants once more.

When the account has to stay usable, remove foreign identities first (step 2),
because a linked one signs in again after any revocation. Then set a new
password with `Change.EndAccess`, check the e-mail address and call
`ResetTwoFactor` with `WithEndAccess()`. Nothing is revoked a second time, so
a consent in flight can leave a grant: disable the account when in doubt.

## More than one process

Each process has its own RBAC engine. The `Service` reloads the engine of the
process that made the change; tell the others to reload, or reload them on a
timer. Database checks, such as the caller check, are current in every
process.
