---
title: Testing stores
weight: 40
summary: "Open throwaway databases with sqlitetest, keep write transactions short with its guard, and test busy and constraint paths."
---

## A database per test

`sqlitetest.Open(tb, opts...)` opens a new database in `tb.TempDir()` and
closes it at cleanup. Parallel tests each get their own file, so they never
share state:

```go
import (
    "testing"

    _ "modernc.org/sqlite"

    "github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func TestCreateOrder(t *testing.T) {
    t.Parallel()
    db := sqlitetest.Open(t)
    store := orders.New(db) // your store, migrated in New or here
    // ...
}
```

Pass `sqlitedb` options with `sqlitetest.With(...)` and change the file name
with `sqlitetest.Name`.

## The slow-transaction guard

The single writer makes every slow write transaction a delay for all other
writers. `sqlitetest.Open` installs an observer that fails the test
(`tb.Errorf`) when a successful `Tx` held the write lock for longer than
the limit:

| Setting | Effect |
| ------- | ------ |
| default | `DefaultTxMax`, 100 ms (x5 with `-race`) |
| `SQLITETEST_TX_MAX=500ms` | raises the default on slow machines (x5 with `-race`) |
| `sqlitetest.TxMax(d)` | sets the limit exactly; `0` turns the guard off |
| `sqlitetest.Exempt("seed", ...)` | ignores transactions with these names |

Read transactions and failed transactions are not checked. Exempt only
work that is meant to be big, such as a seed or a one-off migration, and
keep the name stable so the exemption stays narrow.

## Test busy paths

Two `DB` values on the same file compete for the write lock just like two
processes. Open the second one with `WithBusyTimeout(0)` so that it sees
`SQLITE_BUSY` at once, and hold the lock from the first one inside a
transaction:

```go
path := filepath.Join(t.TempDir(), "shared.db")
a, _ := sqlitedb.Open(ctx, path)
b, _ := sqlitedb.Open(ctx, path, sqlitedb.WithBusyTimeout(0), sqlitedb.WithMaxAttempts(1))

err := a.Tx(ctx, "holder", func(*sqlitedb.Tx) error {
    // a holds the write lock: b's BEGIN IMMEDIATE fails at once.
    return b.Tx(ctx, "waiter", func(*sqlitedb.Tx) error { return nil })
})
if !sqlitedb.IsBusy(err) {
    t.Fatalf("got %v, want a busy error", err)
}
```

Synchronize with channels, not sleeps, when the two transactions run on
different goroutines.

## Test constraint paths

Insert the conflicting row and branch on `sqlitedb.IsConstraint`, which is
what production code should do too:

```go
err := store.CreateUser(ctx, "ada@example.com")
err = store.CreateUser(ctx, "ada@example.com")
if !errors.Is(err, users.ErrExists) {
    t.Fatalf("duplicate user: %v", err)
}
```

## Observe what ran

`sqlitetest.With(sqlitedb.WithObserver(fn))` sees every transaction before
the guard does. Record `TxInfo.Name` and `Attempts` to assert that a code
path wrote in one transaction, or retried.
