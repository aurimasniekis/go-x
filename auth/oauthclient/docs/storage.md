---
title: Storage and sealing
weight: 30
summary: "SQLite tables and migrations, sealing tokens with keyring and sqlkeystore, several providers and processes, and custom stores."
---

## Sealing

The manager seals access tokens, refresh tokens and PKCE verifiers before they
reach the store, so no store ever holds them in the clear. Each value is bound
to its kind, provider and owner: copied to another row, it does not open.

`keyring.Sealer` fits. Keep the data keys in the same database with the
[sqlkeystore](https://pkg.go.dev/github.com/aurimasniekis/go-x/sqlkeystore)
module and the key-encryption key outside it:

```go
if err := sqlkeystore.Install(ctx, db); err != nil { ... }
kek, err := keyring.LoadKEK("/path/to/kek") // never stored in the database
wrapper, err := keyring.NewLocalWrapper(kek)
kr, err := keyring.Load(ctx, sqlkeystore.New(db), wrapper, []keyring.Purpose{"oauth"})
m, err := oauthclient.New(cfg, store, kr.Sealer("oauth"))
```

If a key is lost, the tokens cannot be opened: calls fail, and users have to
connect again (`Disconnect` still removes the account).

After a key rotation old values stay readable, and every refresh seals both
tokens with the new key. Before retiring the old key version, make sure each
connected account has refreshed since the rotation (`Refresh` with the current
access token forces it) or disconnect it. `sqlkeystore`'s column resealer does
not apply here: the values are bound to provider and owner, not to one ID
column.

## SQLite

`Install` creates two `STRICT` tables; times are INTEGER Unix milliseconds in
`*_at` columns, 0 meaning "not set".

| Table | Holds |
| ----- | ----- |
| `auth_oauthclient_connections` | one row per provider and owner: state, scopes, sealed tokens, times |
| `auth_oauthclient_flows` | pending authorizations: state digest, owner, sealed verifier, expiry |

A table of the same name with other columns, or without `STRICT`, makes
`Install` fail with `ErrSchemaMismatch` and change nothing. To keep the SQL in
your own migrations, copy `oauthclient.Schema` and call `oauthclient.Verify`.
Rename tables with
`oauthclient.WithTables(oauthclient.Tables{Connections: "links"})`, given to
`Install`, `Verify`, `SchemaFor` and `NewSQLiteStore` alike. Expired flows are
deleted when a new one starts.

## Several providers

Give each provider its own manager with `WithProvider("name")`; they can share
a store and a sealer.

## Several processes

Single-flight and the retry of a failed write live in the manager, so run one
manager per provider and database. Writes are compare-and-swap, so a second
process never overwrites a newer record with an older one, but two processes
can present the same rotating refresh token at once, which some providers
answer by revoking the grant.

## Custom stores

Implement `Store`. Each method must be atomic: `Replace` writes only if the
record still has the given `Rev`, and `TakeFlow` reads and deletes in one step
so a state works once. Return errors wrapping `ErrNotConnected`,
`ErrConflict` and `ErrInvalidState` as documented, and keep copies of slices.
The values you receive are already sealed.
