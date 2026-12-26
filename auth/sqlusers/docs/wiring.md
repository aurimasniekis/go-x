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
| `WithRBAC(engine)` | always | reloads grants after a change |
| `WithTokens(tokens)` | with API tokens | revokes the tokens of a disabled, enabled or deleted account |
| `WithHasher(hasher)` | with passwords | hashes new passwords; use the one webapi verifies with |
| `WithRevoke(f)` | with auth/oauth | ends anything else |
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
`WithRecord`: see [Recording changes](recording.md).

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

## Routes

The module has no HTTP handlers: write yours and guard them.

- A context **without** a principal is a system call (setup, command line).
  A request that skipped your authentication middleware looks the same, so
  put `api.Browser()` or `api.Authenticate()` and `api.RequirePermission`
  in front of every route that reaches the `Service`.
- Every write checks in the database that the caller is still an enabled
  administrator. It does not look at the scope of an API token: a token of an
  administrator passes, so guard with `RequirePermission`, which does.
- An `Update` that sets only `DisplayName` or `Email` is not checked, so
  that users can edit their profile. Check there that the account is their
  own, or that they are an administrator.
- Reads (`Get`, `List`, `Group`, `Groups`, `HasUsers`) are not checked.
- Send `Account.Version` as the version of the form, and pass it back.

## The first account

`CreateFirst` works only while no account exists and does not look at the
caller. Whoever reaches it first becomes the administrator, so protect the
setup route, for example with a setup code or by creating the account from
the command line. Until it exists, SSO sign-ups are refused.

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
tokens and OAuth grants are revoked. A request that was already in flight can
still store a session or a token after that; it does not work while the
account is disabled, and enabling the account revokes everything again, in the
same transaction. So `WithRevoke` runs on disable, on enable and on delete.

A new password ends the sessions, but the same race exists: a sign-in that
checked the old password just before the change can create a session just
after it, and that session works. After resetting the password of an account
you believe is in someone else's hands, disable and enable it.

## Recovering a compromised account

1. Disable it. This ends its sessions, tokens and grants.
2. Look at `Store.Identities` and remove any SSO identity that is not the
   owner's with `Store.UnlinkIdentity`. `Account` does not show identities,
   and a linked one signs in whatever the password is. The last identity of an
   account without a password can only be removed after setting one.
3. Set a new password, check the e-mail address, and call `ResetTwoFactor`,
   because the second factor may be the intruder's.
4. Enable it.

## More than one process

Each process has its own RBAC engine. The `Service` reloads the engine of the
process that made the change; tell the others to reload, or reload them on a
timer. Database checks, such as the caller check, are current in every
process.
