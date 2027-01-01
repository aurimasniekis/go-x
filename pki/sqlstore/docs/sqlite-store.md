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
the same `WithTable` option to `Install`, `Verify` and `New`. An SQL keyword
or a name starting with `sqlite_` is accepted as an option and fails in
`Install`.

Open the database with `sqlitedb.SynchronousFull`: the level is a property of
the handle, and a revocation has to survive a power loss. `New` returns
`sqlstore.ErrNotDurable` for a weaker level unless `WithWeakDurability` is
given. It reads the level once, on the writer connection of the handle it was
given.

## Several processes

A save replaces only the version that the writer read. A Manager with an older
document gets `ca.ErrConflict` and changes nothing:

```go
err := m.Revoke(ctx, domain, number, "key leaked")
for tries := 1; errors.Is(err, ca.ErrConflict) && tries < 3; tries++ {
    if err := m.Reload(ctx, domain); err != nil {
        return err
    }
    err = m.Revoke(ctx, domain, number, "key leaked")
}
```

Limit the attempts: after a restore, a Manager that was not restarted can
conflict for as long as it runs.

`Revoke` can also return `ca.ErrStillTrusted` after it saved the revocation;
[the rotation guide of pki/ca](https://aurimasniekis.github.io/go-x/modules/pki/ca/rotation/) says what to do then.

Saving does not tell other processes. Each keeps issuing with what it loaded
until its next `Reload` or `Maintain`.

A version is the time of the save in Unix milliseconds, or one more than the
version before if that is higher. So a row that was deleted and created again,
or restored to an older version, gets versions that running processes do not
hold. That stops working when the clock went back, so keep restarting the
processes after a restore.

## Change a CA in your transaction

`store.InTx(q)` is a `ca.Store` that reads and writes through `q`, such as a
`*sqlitedb.Tx` or a `*sql.Tx`. A Manager built over it inside the transaction
makes its change together with your rows: both commit or neither does.

```go
// opts are the options of every Manager of the service, such as the recorder,
// the leaf lifetime, the announce time and the activate check.
m, err := ca.New(store, sealer, opts...) // lives as long as the service

// ...

var stillTrusted error
err = db.Tx(ctx, "tenant.remove", func(tx *sqlitedb.Tx) error {
    stillTrusted = nil // db.Tx may run this again
    inTx, err := ca.New(store.InTx(tx), sealer,
        append(slices.Clone(opts), ca.WithMaxStateAge(time.Nanosecond))...)
    if err != nil {
        return err
    }
    switch err := inTx.Revoke(ctx, name, number, "tenant removed"); {
    case errors.Is(err, ca.ErrStillTrusted):
        stillTrusted = err // saved; report it after the commit
    case err != nil:
        return err
    }
    return deleteTenant(ctx, tx, name)
})

// Reload whatever the transaction returned: an error can leave open whether
// it committed, and ctx may have ended just after the commit.
reloadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
defer cancel()
if reloadErr := m.Reload(reloadCtx, name); reloadErr != nil {
    // Unless the error is ca.ErrUnknownDomain, ca.ErrSeal or ca.ErrCorrupt,
    // which make m forget the domain, m still trusts the old state: retry
    // until Reload succeeds, or stop issuing for name.
    return errors.Join(err, reloadErr)
}
if err != nil {
    return err
}
return stillTrusted // nil, or the revoked keys are still accepted
```

Rules for the Manager inside the transaction:

- **One per transaction**, made inside the function. It keeps what it saved
  even when the transaction rolls back, and `db.Tx` may run the function again.
- **The same options** as the long-lived Manager. Without them the announce
  time, the activate check or the audit record is silently missing.
- **`ca.WithMaxStateAge(time.Nanosecond)`**, after the shared options. The
  Manager then reads the store again at every use, which fails once the
  transaction has ended: a Manager that was kept returns `ca.ErrStale` instead
  of using a state that was rolled back or has changed. For this `q` must be a
  transaction (`*sqlitedb.Tx` or `*sql.Tx`), not a pool. The age is measured
  with the Manager's clock: with a `ca.WithClock` that stands still, as in some
  tests, a kept Manager does not go stale.
- **Lifecycle changes only.** Issue certificates with a long-lived Manager over
  the Store itself, after the commit.
- **Do not save through a long-lived Manager inside the transaction**: its
  write waits for the writer that the transaction holds, until its context
  ends, and for ever without a deadline.
- **Audit.** A recorder passed to it must not need that writer either, so a
  sink that stores in the same database through its own transaction does not
  work here. Use a sink that writes elsewhere, such as a log: an event is
  recorded before the save, so a rollback then leaves a record of a change that
  did not happen. Or make the recorder inside the function, with a sink that
  writes through `tx`: its records commit and roll back with the change.

The same methods with the `Querier` as an argument are `LoadTx`, `SaveTx` and
`DomainsTx`.
