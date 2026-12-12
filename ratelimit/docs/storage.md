---
title: Implementing a BackoffStore
weight: 30
summary: "Store backoff state in your database: the contract, an SQL schema, atomic updates across instances, removing stale rows and running the conformance tests."
---

`Backoff` keeps one small record per key in a `BackoffStore`:

```go
type BackoffStore interface {
    Get(ctx context.Context, key string) (BackoffState, bool, error)
    Put(ctx context.Context, key string, s BackoffState) error
    Delete(ctx context.Context, key string) error
}
```

`MemoryStore` implements it in memory. For anything with more than one
instance, or that must not forget failures on restart, implement it on
your database.

## The contract

- `Get` of a key with no record returns the zero state, `false` and a
  nil error. Return an error only when the store itself failed.
- `Put` replaces the record for the key.
- `Delete` of a key with no record is not an error.
- Keys are opaque strings: any bytes, including the empty string and
  non-ASCII text, up to at least 255 bytes. Compare them exactly, without
  case folding or trimming.
- Keep `LastFailure` to at least millisecond precision. Time zones do
  not matter; `Backoff` compares instants.
- The store must be safe for concurrent use and should return the
  context's error when `ctx` is done.

Errors from the store reach callers wrapped. Do not put the key in your
errors: keys are account names and addresses.

## An SQL schema

```sql
CREATE TABLE login_backoff (
    key          TEXT PRIMARY KEY,
    failures     INTEGER NOT NULL,
    last_failure TIMESTAMP WITH TIME ZONE NOT NULL
);
```

```go
func (s *SQLStore) Get(ctx context.Context, key string) (ratelimit.BackoffState, bool, error) {
    var st ratelimit.BackoffState
    err := s.db.QueryRowContext(ctx,
        "SELECT failures, last_failure FROM login_backoff WHERE key = $1", key,
    ).Scan(&st.Failures, &st.LastFailure)
    if errors.Is(err, sql.ErrNoRows) {
        return ratelimit.BackoffState{}, false, nil
    }
    if err != nil {
        return ratelimit.BackoffState{}, false, fmt.Errorf("backoff store: get: %w", err)
    }
    return st, true, nil
}

func (s *SQLStore) Put(ctx context.Context, key string, st ratelimit.BackoffState) error {
    _, err := s.db.ExecContext(ctx, `
        INSERT INTO login_backoff (key, failures, last_failure) VALUES ($1, $2, $3)
        ON CONFLICT (key) DO UPDATE SET failures = $2, last_failure = $3`,
        key, st.Failures, st.LastFailure)
    if err != nil {
        return fmt.Errorf("backoff store: put: %w", err)
    }
    return nil
}
```

`Delete` is a plain `DELETE ... WHERE key = $1`.

## Several instances

`Backoff.Fail` reads the record, adds one and writes it back. Within one
process it holds a lock per key, so no failure is lost. Two instances
recording a failure for the same key at the same moment can both read the
same count, and one failure is lost. That gives an attacker spreading
guesses over instances at most one extra attempt per instance per step of
the schedule, which is usually acceptable. If it is not, serialize the
update in the store, for example by taking a row lock (`SELECT ... FOR
UPDATE` in a transaction that spans `Get` and `Put`) or by routing
logins for one account to one instance.

## Removing stale records

`Backoff` ignores a record once `max(decay, current delay)` has passed
since its last failure, but does not delete it, because a delete could
race with a new failure. Delete old rows periodically:

```sql
DELETE FROM login_backoff WHERE last_failure < $1  -- now minus the decay
```

With the default decay (24 h) and maximum delay (15 min), any cutoff at
least 24 hours ago is safe. `MemoryStore.Prune` does the same in memory.

## Conformance tests

Package `ratelimittest` runs the contract against your store, including
a `Backoff` on top of it:

```go
func TestSQLStore(t *testing.T) {
    ratelimittest.TestBackoffStore(t, func(t *testing.T) ratelimit.BackoffStore {
        return newEmptySQLStore(t) // a fresh table, dropped in t.Cleanup
    })
}
```

`newStore` is called once per subtest and must return an empty store.
The subtests run one after another, so they can share a database.
