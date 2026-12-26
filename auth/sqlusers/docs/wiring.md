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
| `WithTokens(tokens)` | with API tokens | revokes a disabled or deleted account's tokens |
| `WithHasher(hasher)` | with passwords | hashes new passwords; use the one webapi verifies with |
| `WithRevoke(f)` | with auth/oauth | ends anything else |
| `WithCaller(f)` | rarely | finds the caller when it is not a `webapi.Principal` |

`Policy.Default` and `Policy.Domain` must equal the store's
`WithDefaultRole` and `WithDomain`; `NewService` refuses a mismatch.

With [auth/oauth](../../oauth/README.md), revoke the grants of the account:

```go
sqlusers.WithRevoke(func(ctx context.Context, tx *sqlitedb.Tx, userID, reason string) error {
    _, err := oauthServer.RevokeGrantsTx(ctx, tx, oauth.GrantSelector{UserID: userID}, reason)
    return err
})
```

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
with the store's default role. A disabled account cannot sign in this way,
and no new account takes its place.

An e-mail address on an account is **unverified** (except as the provider
reported it at sign-up) and **not unique**, and nothing finds an account by
it. An app that sends password or sign-in links must verify the address
first, and restrict who may change it.

## Disabling

A disabled account does not exist for the sign-in lookups, and its sessions,
tokens and OAuth grants are revoked, so enabling it brings none of them back.
A sign-in that is in flight while the account is disabled can still create a
session; it does not work while the account is disabled. To end such a
session before enabling an account again, call `RevokeUser` on the session
manager.

## More than one process

Each process has its own RBAC engine. The `Service` reloads the engine of the
process that made the change; tell the others to reload, or reload them on a
timer. Database checks, such as the caller check, are current in every
process.
