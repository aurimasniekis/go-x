---
title: Implementing a BackoffStore
weight: 30
summary: "Store backoff state in your database: the contract, an SQL schema with the atomic update as one upsert, removing stale rows and running the conformance tests."
---

`Backoff` keeps one small record per key in a `BackoffStore`:

```go
type BackoffStore interface {
    Get(ctx context.Context, key string) (BackoffState, bool, error)
    Update(ctx context.Context, key string, u BackoffUpdate) (BackoffState, error)
    Reset(ctx context.Context, key string) error
}
```

`MemoryStore` implements it in memory. For anything with more than one
instance, or that must not forget failures on restart, implement it on
your database.

## The record

`BackoffState` has five fields:

| Field | Meaning |
| ----- | ------- |
| `Failures` | failures since the key was reset or forgotten |
| `LastFailure` | when the latest failure was recorded |
| `Pending` | attempts started with `Attempt` and not yet resolved |
| `LastAttempt` | when the latest attempt was started |
| `Started` | attempts started since the key was reset or forgotten; only ever grows, so `Attempt` can detect a concurrent attempt even if another was withdrawn meanwhile |

## The contract

- `Get` of a key with no record returns the zero state, `false` and a
  nil error. Return an error only when the store itself failed.
- `Update` replaces the record with `u.Apply(record, found)` and returns
  the result, **atomically**: two updates of one key, from any instance,
  must never both start from the same old record. `BackoffUpdate.Apply`
  is the reference for what an update does:
  - a missing record, or one whose two times are both at or before
    `u.ForgetBefore`, starts fresh: zero counts, both times `u.Now`;
  - `u.Failures` and `u.Pending` are added to the counts, which never go
    below zero;
  - a positive `u.Failures` moves `LastFailure` to `u.Now`, and a
    positive `u.Pending` moves `LastAttempt` to `u.Now`, but never
    backwards;
  - `Started` grows by `u.Pending` when that is positive and otherwise
    stays; a withdraw or resolution never lowers it.
- `Reset` deletes the record. Resetting a key with no record is not an
  error.
- Keys are opaque strings: any bytes, including the empty string and
  non-ASCII text, up to at least 255 bytes. Compare them exactly, without
  case folding or trimming.
- Keep times to at least millisecond precision. Time zones do not
  matter; `Backoff` compares instants.
- The store must be safe for concurrent use and should return the
  context's error when `ctx` is done.

Errors from the store reach callers wrapped. Do not put the key in your
errors: keys are account names and addresses.

## An SQL schema

```sql
CREATE TABLE login_backoff (
    key          TEXT PRIMARY KEY,
    failures     INTEGER NOT NULL,
    last_failure TIMESTAMP WITH TIME ZONE NOT NULL,
    pending      INTEGER NOT NULL,
    last_attempt TIMESTAMP WITH TIME ZONE NOT NULL,
    started      INTEGER NOT NULL
);
```

`Update` is one upsert. Inside `DO UPDATE`, every column of `b` is the
old row, so the statement is atomic without a transaction or row lock
(PostgreSQL shown; other databases spell the upsert and `GREATEST` their
own way):

```go
const updateSQL = `
INSERT INTO login_backoff AS b (key, failures, last_failure, pending, last_attempt, started)
VALUES ($1, GREATEST($4::int, 0), $2, GREATEST($5::int, 0), $2, GREATEST($5::int, 0))
ON CONFLICT (key) DO UPDATE SET
    failures = GREATEST(CASE WHEN GREATEST(b.last_failure, b.last_attempt) <= $3
        THEN 0 ELSE GREATEST(b.failures, 0) END + $4::int, 0),
    pending = GREATEST(CASE WHEN GREATEST(b.last_failure, b.last_attempt) <= $3
        THEN 0 ELSE GREATEST(b.pending, 0) END + $5::int, 0),
    started = GREATEST(CASE WHEN GREATEST(b.last_failure, b.last_attempt) <= $3
        THEN 0 ELSE GREATEST(b.started, 0) END + GREATEST($5::int, 0), 0),
    last_failure = CASE
        WHEN GREATEST(b.last_failure, b.last_attempt) <= $3 THEN $2
        WHEN $4::int > 0 THEN GREATEST(b.last_failure, $2)
        ELSE b.last_failure END,
    last_attempt = CASE
        WHEN GREATEST(b.last_failure, b.last_attempt) <= $3 THEN $2
        WHEN $5::int > 0 THEN GREATEST(b.last_attempt, $2)
        ELSE b.last_attempt END
RETURNING failures, last_failure, pending, last_attempt, started`

func (s *SQLStore) Update(ctx context.Context, key string, u ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
    var st ratelimit.BackoffState
    err := s.db.QueryRowContext(ctx, updateSQL, key, u.Now, u.ForgetBefore, u.Failures, u.Pending).
        Scan(&st.Failures, &st.LastFailure, &st.Pending, &st.LastAttempt, &st.Started)
    if err != nil {
        return ratelimit.BackoffState{}, fmt.Errorf("backoff store: update: %w", err)
    }
    return st, nil
}
```

`Get` is a plain `SELECT failures, last_failure, pending, last_attempt, started
... WHERE key = $1` that returns `false` on `sql.ErrNoRows`, and
`Reset` a plain `DELETE ... WHERE key = $1`.

If your database cannot express the update as one statement, read the
row, call `u.Apply` and write the result inside a transaction that locks
the row (`SELECT ... FOR UPDATE`), or with a compare-and-swap loop in a
key-value store. Never split it into a read and a separate, unguarded
write: concurrent updates would then lose counts.

## Running in the caller's transaction

A login that fails should record the failure in the same transaction as
the rest of the request (an audit event, a counter), so that both commit
or roll back together. A store opts in by also implementing `TxStore`,
whose methods mirror the plain ones and take a `Querier` right after
`ctx`:

```go
type TxStore interface {
    BackoffStore
    GetTx(ctx context.Context, q Querier, key string) (BackoffState, bool, error)
    UpdateTx(ctx context.Context, q Querier, key string, u BackoffUpdate) (BackoffState, error)
    ResetTx(ctx context.Context, q Querier, key string) error
}
```

`Querier` is the three `ExecContext`, `QueryContext` and
`QueryRowContext` methods, satisfied by `*sql.DB`, `*sql.Tx`, `*sql.Conn`
and `sqlitedb.Tx`. Your SQL store runs the same statements as for the plain
methods, on `q` instead of its own handle (so `Update` stays one upsert),
and never begins, commits or keeps `q`. The plain methods stay as they are.

The caller uses the `Tx` methods of `Backoff`, which return
`ErrTxUnsupported` when the store is not a `TxStore` instead of writing
outside the transaction:

```go
tx, err := db.BeginTx(ctx, nil)
// ...
if err := throttle.FailTx(ctx, tx, keys...); err != nil {
    return err
}
// write the audit event on tx, then:
return tx.Commit()
```

`MemoryStore` implements `TxStore` and ignores `q` (a nil `q` is fine), but
cannot roll back. Note that a rolled-back transaction also rolls back the
failure, so record failures in a transaction that commits on the failure
path. See [transaction-scoped stores](../../docs/content/docs/transactions.md) for the
convention.

## Several instances

Because every change is one atomic `Update`, instances sharing a store
never lose a failure, and `Attempt` bounds parallel guesses across them:
an attempt is recorded as pending before the credential is checked, and
any attempt that finds, through the `Started` counter, that another
attempt was recorded in between, and that the others put the key into a
delay, is withdrawn and refused. No locking across instances is needed.

## Removing stale records

`Backoff` forgets a record once `max(decay, maximum delay)` has passed
since its last failure and its last attempt, but does not delete it,
because a delete could race with a new failure. Delete old rows
periodically:

```sql
DELETE FROM login_backoff
WHERE last_failure < $1 AND last_attempt < $1  -- now minus the decay
```

With the default decay (24 h) and maximum delay (15 min), any cutoff at
least 24 hours ago is safe. `MemoryStore.Prune` does the same in memory.

## Conformance tests

Package `ratelimittest` runs the contract against your store, including
concurrent updates that must not lose a change and a `Backoff` on top of
it:

```go
func TestSQLStore(t *testing.T) {
    ratelimittest.TestBackoffStore(t, func(t *testing.T) ratelimit.BackoffStore {
        return newEmptySQLStore(t) // a fresh table, dropped in t.Cleanup
    })
}
```

For a `TxStore`, also run `TestBackoffTxStore`. Its second function
returns the querier to pass: a transaction on your test database, or a
`ratelimittest.FakeQuerier` for a store that never uses it:

```go
func TestSQLStoreTx(t *testing.T) {
    ratelimittest.TestBackoffTxStore(t,
        func(t *testing.T) ratelimit.TxStore { return newEmptySQLStore(t) },
        func(t *testing.T) ratelimit.Querier { return newTx(t) }) // rolled back in t.Cleanup
}
```

`newStore` is called once per subtest and must return an empty store.
The subtests run one after another, so they can share a database.
