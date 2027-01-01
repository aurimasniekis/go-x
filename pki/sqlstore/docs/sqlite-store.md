---
title: CAs in SQLite
weight: 10
summary: "Keep the state of pki/ca in SQLite: schema, several processes, conflicts and changes inside your own transaction."
---

## Create the table

`sqlstore.Install` creates `pki_ca_domains` and is safe to call on every
start. With your own migrations, copy `sqlstore.Schema` (or the result of
`sqlstore.SchemaFor(sqlstore.WithTable("my_ca"))`) into them and call
`sqlstore.Verify` on start. Both fail with
`sqlitedb.ErrSchemaMismatch` when a table of that name has other columns. Pass
the same `WithTable` option to `Install`, `Verify` and `New`.

Open the database with `sqlitedb.SynchronousFull`: the level is a property of
the handle, and a revocation has to survive a power loss.

## Several processes

A save replaces only the version that the writer read. A Manager with an older
document gets `ca.ErrConflict` and changes nothing:

```go
err := m.Revoke(ctx, domain, number, "key leaked")
if errors.Is(err, ca.ErrConflict) {
    if err := m.Reload(ctx, domain); err != nil {
        return err
    }
    err = m.Revoke(ctx, domain, number, "key leaked") // and so on
}
```

`Revoke` can also return `ca.ErrStillTrusted` after it saved the revocation;
[the rotation guide of pki/ca](https://aurimasniekis.github.io/go-x/modules/pki/ca/rotation/) says what to do then.

Saving does not tell other processes. Each keeps issuing with what it loaded
until its next `Reload` or `Maintain`.

## Change a CA in your transaction

`store.InTx(q)` is a `ca.Store` that reads and writes through `q`, such as a
`*sqlitedb.Tx` or a `*sql.Tx`. A Manager built over it inside the transaction
makes its change together with your rows: both commit or neither does.

```go
err := db.Tx(ctx, "tenant.remove", func(tx *sqlitedb.Tx) error {
    inTx, err := ca.New(store.InTx(tx), sealer)
    if err != nil {
        return err
    }
    if err := inTx.Revoke(ctx, name, number, "tenant removed"); err != nil &&
        !errors.Is(err, ca.ErrStillTrusted) {
        return err
    }
    return deleteTenant(ctx, tx, name)
})
if err == nil {
    err = m.Reload(ctx, name) // m is your long-lived Manager
}
```

Rules for that Manager:

- **One per transaction**, made inside the function. It keeps what it saved
  even when the transaction rolls back, and `db.Tx` may run the function again.
- **Lifecycle changes only.** Issue certificates with a long-lived Manager over
  the Store itself, after the commit.
- **Do not save through a long-lived Manager inside the transaction**: its
  write waits for the writer that the transaction holds.
- **Audit.** A recorder passed to it must not need that writer either, so a
  sink that stores in the same database through its own transaction does not
  work here. An event is recorded before the save, so a rollback leaves a
  record of a change that did not happen.

The same methods with the `Querier` as an argument are `LoadTx`, `SaveTx` and
`DomainsTx`.
