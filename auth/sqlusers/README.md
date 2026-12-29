# auth/sqlusers

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auth/sqlusers.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/sqlusers)

Accounts, roles and groups in SQLite, for services that sign users in with
[auth/webapi](../webapi/README.md) and authorize them with
[auth/rbac](../rbac/README.md). It gives you:

- a `Store` that is the `webapi.UserStore`, `webapi.IdentityLinker` and
  `rbac.GrantLoader` of the service;
- a `Service` that administers accounts and groups: it confirms in the
  transaction of every write that the request's session or API token still
  works, checks the caller (administrators, and optionally managers who cannot
  touch administrators), never removes the last usable administrator, ends sessions, tokens and
  grants when an account is disabled or deleted (and, on request, with a
  password or two-factor reset), and reloads RBAC;
- `WithRecord`, which calls your function in the transaction of every change,
  for audit entries, change feeds and outgoing events.

[auth/sqlstore](../sqlstore/README.md) keeps the sessions and tokens;
accounts are this module's job. Both must share one database file.

An account change a signed-in user asks auth/webapi for, such as a new
password, is stored only if the session is still live and the account
unchanged when it is written: see
[changes a signed-in user asks for](docs/wiring.md). With
`webapi.WithStrictAudit` it is stored together with auth/webapi's audit event
(see [Recording changes](docs/recording.md)).

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/sqlusers
```

## Usage

```go
if err := sqlusers.Install(ctx, db); err != nil { // db is a *sqlitedb.DB
    return err
}
store := sqlusers.New(db, sqlusers.WithDefaultRole("viewer"))
engine, err := rbac.New(ctx, policy, store)
// ... sessions, tokens and hasher as usual
users, err := sqlusers.NewService(store,
    sqlusers.Policy{Admin: "admin", Roles: []rbac.Role{"admin", "viewer"}, Default: "viewer"},
    sqlusers.WithSessions(sessions), // required
    sqlusers.WithRBAC(engine),       // required
    sqlusers.WithTokens(tokens),     // if the app issues API tokens
    sqlusers.WithHasher(hasher),     // for passwords
)
// The first account, while there is none.
admin, err := users.CreateFirst(ctx, sqlusers.NewAccount{Username: "alice", Password: pw})
// Later accounts; Disabled keeps one from signing in until Update enables it.
bob, err := users.Create(ctx, sqlusers.NewAccount{Username: "bob", Password: pw2, Disabled: true})
```

Pass `store` as `webapi.Config.Users`.
A write for a request whose session or API token has ended stores nothing.
Upgrading from 0.2.1 or older? Read
[what changes](docs/wiring.md). A context that carries a signed-in
principal is checked as that caller; a context without one is a system call,
so **guard the routes** that reach the `Service`. Routes with another kind of
sign-in, such as auth/oauth access tokens, also need
[`WithCaller`](docs/wiring.md).

## Ending all access

A new password and a two-factor reset end the sessions only. When an account
may be in someone else's hands, end its API tokens and OAuth grants with it:

```go
_, err = users.Update(ctx, id, sqlusers.Change{Password: &pw, EndAccess: true}, version)
_, err = users.ResetTwoFactor(ctx, id, sqlusers.WithEndAccess())
```

OAuth grants need a [`WithRevoke`](docs/wiring.md) function. See
[recovering a compromised account](docs/wiring.md) for the other steps.

## Recording changes

`WithRecord` on the store calls a function for every write of an account,
group, membership, role or identity link, last and in the same transaction, so
the entry is saved if and only if the change is.

```go
store := sqlusers.New(db, sqlusers.WithRecord(
    func(ctx context.Context, tx *sqlitedb.Tx, c sqlusers.Recorded) error {
        who, _ := webapi.PrincipalFrom(ctx) // the caller's context
        return insertAudit(ctx, tx, who.UserID, c) // your table
    }))
```

`Recorded.RevokedTokens` says how many API tokens the write revoked.

See [Recording changes](docs/recording.md) for the list of writes and rules.

## Reading in a transaction

`users.GetTx(ctx, tx, id)` is `Get` inside your transaction, also from a
`WithRecord`, `WithConfirm` or `WithRevoke` function. A disabled account
comes with its roles, so check `Disabled` before granting anything.

## Errors

Test with `errors.Is`; each error carries an
[apperr](../../apperr/README.md) code, so the HTTP status follows.

| Error | Code | HTTP |
| ----- | ---- | ---- |
| `webapi.ErrSessionEnded` (the request's session or token ended) | `unauthenticated` | 401 |
| `ErrNotFound` | `not_found` | 404 |
| `ErrUsernameTaken`, `ErrGroupNameTaken` | `already_exists` | 409 |
| `ErrInvalidUsername`, `ErrInvalidDisplayName`, `ErrInvalidGroupName`, `ErrInvalidDescription`, `ErrInvalidEmail`, `ErrUnknownRole`, `ErrPasswordRequired` | `validation_failed` | 422 |
| `ErrNotAdmin`, `ErrOwnRole` | `forbidden` | 403 |
| `ErrLastAdmin`, `ErrUsersExist`, `ErrEmailChanged` | `conflict` | 409 |
| `ErrInvalidOption` (`CreateFirst` of a disabled account) | `validation_failed` | 422 |
| `ErrVersion` | `precondition_failed`, or `precondition_required` without a version | 412, 428 |
| `ErrReload` (the change is saved) | `internal_error` | 500 |

## Guides

- [Wiring](docs/wiring.md): the collaborators, routes, SSO and OAuth.
- [Roles and groups](docs/roles-and-groups.md): the rules every change follows,
  and managers.
- [Recording changes](docs/recording.md): audit entries and events that cannot
  get lost.
- [Moving from your own tables](docs/migrating.md).

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). The tables are part of the API.
