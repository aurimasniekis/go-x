# pki/sqlstore

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/pki/sqlstore.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/pki/sqlstore)

SQLite store for pki/ca: one document per trust domain with compare-and-swap, Install and Verify, and writes in the caller's transaction, through sqlitedb.

[pki/ca](../ca) ships stores in memory and in a private directory that one
process owns. `sqlstore.Store` keeps the same documents in a SQLite database
through [sqlitedb](../../sqlitedb), for a service that already has one, for
several processes, and for CA changes that belong to a transaction.

## Install

```sh
go get github.com/aurimasniekis/go-x/pki/sqlstore@latest
```

## Usage

```go
db, err := sqlitedb.Open(ctx, path, sqlitedb.WithSynchronous(sqlitedb.SynchronousFull))
if err != nil {
    return err
}
if err := sqlstore.Install(ctx, db); err != nil { // table pki_ca_domains
    return err
}
store, err := sqlstore.New(ctx, db) // ErrNotDurable without SynchronousFull
if err != nil {
    return err
}
opts := []ca.Option{ca.WithRecorder(rec)} // for every Manager of the service
m, err := ca.New(store, kr.Sealer("pki-ca"), opts...)
```

In the caller's transaction, with a Manager that lives as long as it does:

```go
err := db.Tx(ctx, "tenant.create", func(tx *sqlitedb.Tx) error {
    if err := insertTenant(ctx, tx, name); err != nil {
        return err
    }
    // The same options, and a state age that makes a kept Manager fail.
    inTx, err := ca.New(store.InTx(tx), kr.Sealer("pki-ca"),
        append(slices.Clone(opts), ca.WithMaxStateAge(time.Nanosecond))...)
    if err != nil {
        return err
    }
    _, err = inTx.Create(ctx, name, ca.Spec{})
    return err
})
```

## Limits

- **Open the database with `SynchronousFull`.** With the sqlitedb default a
  power loss can undo the last commits, a revocation among them, so `New`
  returns `ErrNotDurable`. `WithWeakDurability` accepts that loss. The check
  runs once and does not cover a `Querier` from another handle.
- **The file is trusted for integrity.** Private keys are sealed by the
  Manager; certificates, states and names are not, and whoever can write the
  file can change what is trusted or put an old document back.
- **`ca.Manager` has no `Tx` methods.** To join a transaction, build a Manager
  over `store.InTx(tx)` inside it and drop it there. See the guide for its
  options and for what it must not do.
- **A conflict is not retried.** A change made with an old document returns
  `ca.ErrConflict`: `Reload` and call again.
- **Restoring a backup** needs a restart of the processes that use it, as with
  every `ca.Store`, and can bring back a revoked generation.
- **Versions rest on the clock.** They are milliseconds since the epoch, or one
  more than the version before. After the clock went back, or with a
  `WithClock` that stands still, a deleted or restored row can repeat a version,
  and a writer with an old document is then not refused.
- **No size limit.** A document grows with every generation, and neither
  `Save` nor `Load` limits it.
- A deleted or replaced key, sealed, can remain in free pages, the
  write-ahead log and backups.

## Guides

- [CAs in SQLite](docs/sqlite-store.md): schema and migrations, several
  processes, transactions and what to do about conflicts.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
