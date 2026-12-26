---
title: Transactions
weight: 20
summary: "Write with Tx and read with ReadTx: BEGIN IMMEDIATE, busy retries, AfterCommit hooks, timestamps, errors and observers."
---

## Write with Tx

`DB.Tx(ctx, name, fn)` runs `fn` inside a transaction on the single writer
connection and commits it when `fn` returns nil:

```go
err := db.Tx(ctx, "orders.create", func(tx *sqlitedb.Tx) error {
    res, err := tx.ExecContext(ctx,
        "INSERT INTO orders (customer, created_at) VALUES (?, ?)", customer, tx.NowMillis())
    if err != nil {
        return err
    }
    id, err := res.LastInsertId()
    if err != nil {
        return err
    }
    tx.AfterCommit(func() { notify(id) })
    return nil
})
```

- The transaction starts with `BEGIN IMMEDIATE`, so it takes the write lock
  up front. A deferred `BEGIN` would take it at the first write and could
  then fail half-way with `SQLITE_BUSY`.
- `name` identifies the transaction to observers and to the sqlitetest
  guard. Use a stable `area.action` name; it may be empty.
- `Tx`'s `ExecContext`, `QueryContext`, `QueryRowContext` and
  `PrepareContext` have the signatures of `*sql.Tx`, so generated query
  code that takes a `DBTX` interface (sqlc and similar) accepts a `*Tx`.
- Never end the transaction yourself (`COMMIT`, `ROLLBACK`) through it.

## Keep transactions short and repeatable

There is one writer. While `fn` runs, every other write waits. In `fn`:

- touch only the database: no network calls, file writes, channel waits or
  sleeps;
- compute what you can before `Tx`, and do side effects in `AfterCommit`.

`Tx` may run `fn` more than once (see below), so `fn` must be safe to
re-run: it must not change anything outside the transaction (no counters, no
file writes, no published events), because a busy attempt is rolled back and
`fn` runs again, up to 5 attempts. Put side effects in `AfterCommit`, which
runs once. `WithMaxAttempts(1)` disables the retry, so `fn` runs once and a
busy error is returned as it is.

## Pitfalls inside fn

- Do not call `db.Tx` from inside fn: the nested call waits for the writer
  connection fn itself holds and blocks until ctx ends. Use the `Tx` you
  were given.
- Close every `*sql.Rows` before fn returns (`defer rows.Close()`). A
  transaction cannot end while a result set is open, so an unclosed one
  hangs the call, holds the write lock and makes `DB.Close` time out.

## Busy retries

If an attempt fails with `SQLITE_BUSY` or `SQLITE_LOCKED` (`IsBusy`): at
`BEGIN IMMEDIATE` after the busy timeout, inside `fn`, or at `COMMIT`,
`Tx` rolls the attempt back, waits a jittered backoff (10 ms, 20 ms, ...
up to 1 s, each between half and all of that) and runs `fn` again.
`WithMaxAttempts` sets the limit (default 5; 1 disables retrying). When the
attempts run out, `Tx` returns the last busy error. A done `ctx` stops the
retries.

## Errors

| Situation | Tx returns |
| --------- | ---------- |
| `fn` returns an error | that error, unchanged (`==` works), after rolling back |
| busy attempts exhausted | the last busy error (`IsBusy` is true) |
| `ctx` done before the commit | an error wrapping `context.Cause(ctx)`, after rolling back |
| `ctx` done once the commit has started | the commit's own result: it is no longer canceled |
| getting the connection, `BEGIN` or `COMMIT` fails | `sqlitedb: tx "name": begin: ...` wrapping the driver error |
| `fn` panics | the panic continues, after rolling back |

`IsConstraint(err)` reports a failed UNIQUE, PRIMARY KEY, NOT NULL, CHECK
or FOREIGN KEY constraint, the usual "already exists" or "still referenced"
answer:

```go
if sqlitedb.IsConstraint(err) {
    return ErrAlreadyExists
}
```

Both functions read the SQLite result code from errors with a `Code() int`
method (modernc.org/sqlite), and otherwise match SQLite's standard messages,
which other drivers pass on.

## AfterCommit

`tx.AfterCommit(fn)` registers a hook that runs after the commit, in
registration order, on the goroutine that called `Tx`, before `Tx` returns
nil. Hooks of failed or retried attempts never run. Use them for anything
that must happen only when the data is durable: publishing an event, waking
a worker, invalidating a cache.

## Timestamps

`tx.Now()` is read from the clock (`WithNow`, default `time.Now`) once per
attempt, after the transaction started. For `Tx` that is after the write
lock was taken, so on a steady clock the timestamps of committed writes
never go backwards. It is in UTC and truncated to microseconds. Store it as `tx.NowMillis()`
(or `sqlitedb.Millis(t)` for other times): go-x tables keep times as
`INTEGER` Unix milliseconds in columns named `*_at`.

```go
var createdAt int64
err := row.Scan(&createdAt)
created := sqlitedb.FromMillis(createdAt) // UTC, == tx.Now() truncated to the millisecond
```

Use a NULL column (`sql.Null[int64]`) for "no time". `Micros`, `FromMicros`
and `Tx.NowMicros` are deprecated; use the millisecond forms.

## Read with ReadTx

`DB.ReadTx(ctx, name, fn)` runs `fn` in a transaction on the reader pool.
Every query in `fn` sees the same snapshot, even while writers commit, and
readers never wait for the writer in WAL mode. Writes inside `fn` fail.
Errors, retries, observers and hooks work as for `Tx`. For a single query,
`db.Read().QueryRowContext(...)` is enough.

A long read transaction keeps the WAL from being checkpointed past its
snapshot, so keep read transactions short too.

## Transactions outside Tx

If you need a transaction on `db.Write()` or `db.Read()` directly, start it
with `BeginTx`. Do not run `BEGIN` as a statement with a context that can be
canceled: modernc.org/sqlite can return the context's error although the
statement took effect, and the connection then goes back to the pool inside
an open transaction. `Tx`, `ReadTx` and `BeginTx` are not affected.

## Observe transactions

`WithObserver` receives a `TxInfo` after every `Tx` and `ReadTx`:

```go
sqlitedb.WithObserver(func(i sqlitedb.TxInfo) {
    txDuration.WithLabelValues(i.Name).Observe(i.Held.Seconds())
    if i.Attempts > 1 {
        busyRetries.Add(float64(i.Attempts - 1))
    }
})
```

| Field | Meaning |
| ----- | ------- |
| `Held` | longest time one attempt held the transaction open (for `Tx`: the write lock) |
| `Wait` | time spent getting a connection and starting the transaction, all attempts |
| `Total` | the whole call, backoff included |
| `Attempts` | 1 without a busy retry |
| `Err` | the returned error |

Observers run before the `AfterCommit` hooks, on the calling goroutine;
keep them fast. The option can be given several times.

## Writes outside Tx

`db.Write()` is the writer `*sql.DB` (one connection). Use it for schema
migrations and maintenance such as `PRAGMA incremental_vacuum`. A
`BeginTx` on it uses the driver's default `BEGIN` and has no busy retry,
so prefer `Tx` for application writes.
