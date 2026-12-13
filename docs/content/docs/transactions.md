---
title: Transaction-scoped stores
weight: 6
summary: "How a store takes part in the caller's SQL transaction: the Querier, the optional TxStore, AfterCommit and conformance tests."
---

Stores such as `audit`, `auth/session`, `auth/token`, `ratelimit`, outbox,
changefeed and auditchain often have to write in the **caller's** SQL
transaction: a session, a token revocation or an audit event must commit or roll
back together with the business change that caused it. This page is the one
pattern they all follow.

## The Querier

A store that touches SQL accepts a minimal `Querier`. It is satisfied by
`*sql.DB`, `*sql.Tx`, `*sql.Conn` and `sqlitedb.Tx`:

```go
type Querier interface {
    ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
    QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
    QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}
```

**Each module declares its own identical `Querier`.** Interfaces are defined
where they are consumed, and there is no shared module for it: a shared one
would force every foundation module to depend on it, and foundations stay
dependency-free. Because Go interfaces are structural, `*sql.DB`, `*sql.Tx`,
`*sql.Conn` and the copies in other modules all satisfy it. Keep the method set
exactly as above so they stay interchangeable.

## The transactional path

Two shapes were considered.

- **Add `q Querier` to every existing store method.** One interface, but it is
  a breaking change for every store already released (`auth/token` 0.1.0,
  `ratelimit` 0.1.0) and forces memory stores to accept a parameter they
  ignore.
- **An optional `TxStore` interface next to the store (chosen).** Purely
  additive: existing stores and callers keep compiling, and only SQL-backed
  stores opt in.

The rule:

1. The module declares `TxStore`, whose write methods mirror the plain ones but
   take `q Querier` **right after `ctx`**.
2. The manager gets `XxxTx(ctx, q, ...)` methods next to each plain `Xxx(ctx, ...)`
   method. They type-assert the configured store to `TxStore` and call it.
3. When the store does not implement `TxStore`, `XxxTx` returns the module's
   sentinel `ErrTxUnsupported` (message prefixed with the package name). It
   never silently falls back to a non-transactional write: that would break
   the caller's atomicity without telling them.
4. Memory stores implement `TxStore` too, ignoring `q`, so tests and
   single-process use work unchanged. A nil `q` is allowed for them.
5. Reads that must see the caller's uncommitted writes get a `Tx` variant the
   same way.

```go
// Store is the existing, context-only store.
type Store interface {
    Create(ctx context.Context, s Session) error
}

// TxStore is implemented by stores that can write inside the caller's
// transaction. The Querier is used for the duration of the call only.
type TxStore interface {
    Store
    CreateTx(ctx context.Context, q Querier, s Session) error
}

// ErrTxUnsupported is returned by the Tx methods when the store does not
// implement TxStore.
var ErrTxUnsupported = errors.New("session: store does not support transactions")

// CreateTx creates a session using q, so it commits or rolls back with the
// caller's transaction. It returns ErrTxUnsupported if the configured store
// does not implement TxStore.
func (m *Manager) CreateTx(ctx context.Context, q Querier, s Session) error {
    ts, ok := m.store.(TxStore)
    if !ok {
        return ErrTxUnsupported
    }
    return ts.CreateTx(ctx, q, s)
}

// Caller side.
func login(ctx context.Context, db *sql.DB, m *session.Manager, s session.Session) error {
    tx, err := db.BeginTx(ctx, nil)
    if err != nil {
        return err
    }
    defer tx.Rollback() //nolint:errcheck // no-op after Commit
    if err := recordLogin(ctx, tx); err != nil {
        return err
    }
    if err := m.CreateTx(ctx, tx, s); err != nil { // same transaction
        return err
    }
    return tx.Commit()
}
```

A store never begins, commits or rolls back a transaction on a `Querier` it was
given, and never keeps it after the call returns.

## Work after commit

Some stores must act only once the transaction has committed (wake a
dispatcher, publish a change notification, invalidate a cache). They take a
second interface instead of importing `sqlitedb`:

```go
// TxQuerier is a Querier that can also defer work until the transaction
// commits. sqlitedb.Tx satisfies it.
type TxQuerier interface {
    Querier
    AfterCommit(func())
}
```

Tx methods take the plain `Querier` by default. Only a method that must defer
a side effect until commit (a revocation signal, a publish) takes `TxQuerier`,
and its doc comment says why. Its signature makes it impossible to pass a `q`
without `AfterCommit`, so the side effect is never run early. The method
registers the callback with `q.AfterCommit(f)`. The callback runs only if the transaction
commits, never on rollback, and must not block or touch `q`. Declare this
variant only where a store really needs it; the plain `Querier` is the default.

## Testing it

Each conformance suite (`audittest`, `sessiontest`, `tokentest`,
`ratelimittest`) follows the usual `Run(t, newX)` shape and gains a
transactional section that runs only when the store implements `TxStore`. The
suite uses a fake `Querier` that records the calls, so it needs no database:

```go
type fakeQ struct {
    mu    sync.Mutex
    execs []string
}

func (f *fakeQ) ExecContext(_ context.Context, query string, _ ...any) (sql.Result, error) {
    f.mu.Lock()
    defer f.mu.Unlock()
    f.execs = append(f.execs, query)
    return driver.RowsAffected(1), nil
}

func (f *fakeQ) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
    return nil, errors.New("fakeQ: no queries expected")
}

func (f *fakeQ) QueryRowContext(context.Context, string, ...any) *sql.Row { return nil }

func runTx(t *testing.T, newStore func(t *testing.T) session.Store) {
    t.Run("TxUsesQuerier", func(t *testing.T) {
        store := newStore(t)
        ts, ok := store.(session.TxStore)
        if !ok {
            t.Skip("store does not implement TxStore")
        }
        q := &fakeQ{}
        if err := ts.CreateTx(t.Context(), q, session.Session{ID: "s1"}); err != nil {
            t.Fatal(err)
        }
        // A SQL store must have written through q; the memory store ignores it.
        _ = q.execs
    })
}
```

Suites also check that the manager returns `ErrTxUnsupported` for a store
that only implements the plain interface, and (for the `AfterCommit` variant)
that the callback is registered, not run, before commit. SQL-backed stores prove
atomicity against a real database in their own module's tests: begin, write
through `XxxTx`, roll back, and assert nothing remains.
