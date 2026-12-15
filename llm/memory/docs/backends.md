---
title: Backends
weight: 50
summary: "The Blobs, BlobLister and Heads interfaces; the Memory, Dir, objstore and SQL backends, how to pair them, and testing your own with memorytest."
---

A store needs two things: somewhere to keep immutable content by hash, and
one compare-and-swap pointer per collection.

```go
type Blobs interface {
    Put(ctx context.Context, scope Scope, sum [32]byte, data []byte) error // existing sum: no-op
    Get(ctx context.Context, scope Scope, sum [32]byte) ([]byte, error)    // ErrNotFound
}
type BlobLister interface { // optional: garbage collection
    List(ctx context.Context, scope Scope) iter.Seq2[[32]byte, error]
    Touch(ctx context.Context, scope Scope, sum [32]byte, at time.Time) error      // ErrNotFound when missing
    Delete(ctx context.Context, scope Scope, sum [32]byte, before time.Time) (bool, error) // only if not touched since before
}
type Heads interface {
    Head(ctx context.Context, scope Scope) (string, error)
    Swap(ctx context.Context, scope Scope, old, next string) error // ErrHeadMoved
}
```

Note content, snapshots and revisions are all blobs. Only changed files are
new, so keeping history is cheap.

`Touch` and `Delete` are the write barrier of
[garbage collection](history.md): once `Touch(sum, at)` has returned nil,
no `Delete(sum, before)` with `before <= at` may remove the object, and a
`Touch` of an object a `Delete` removed returns `ErrNotFound` (the store
then puts it again). The check and the removal in `Delete` must be atomic
with respect to `Touch`.

## Shipped backends

| Backend | Blobs | Heads | Use |
| --- | --- | --- | --- |
| `NewMemory()` | yes | yes | tests, ephemeral stores |
| `NewDir(root)` | yes | yes | one host; several processes may share the root |
| `NewObjstoreBlobs(st)` | yes | no | content in local disk or S3 via the objstore module |
| `NewSQL(db)` | yes | yes | several hosts sharing a database |

**Dir** keeps `<root>/<scope>/.blobs/<aa>/<hash>` and `<root>/<scope>/.head`.
It swaps heads under an exclusive file lock with an atomic rename, waiting
while another process holds the lock. Files and new directories are synced
before a write returns. A touch sets the content file's modification time and counts as done only
when the file is still in place afterwards (a `Delete` may have moved it
while the time was being set); a `Put` never replaces an existing file;
`Delete` first renames the file to a tombstone (`<hash>.del`) that a racing
touch (or read) can still use. Every `Delete` of one object shares that name,
so it then claims the content by renaming the tombstone to a name of its own
(`<hash>.del-<random>`), and only the claimant checks the time and removes the
file (or puts it back when the time is recent). A tombstone left by a crash is
still read, but not collected.
A crash in the middle of a write can leave a temporary file
(`.<hash>.tmp-*`) next to the content; it is never read and can be removed
while nothing writes. The root must be private (0700, owned by the user) and
on a local filesystem, because network filesystems do not keep file locks.

**objstore** blobs live under `<scope>/.blobs/<aa>/<hash>` and are checked on
put and on read. Object stores cannot set modification times, so a touch
writes a small marker object, `<scope>/.touch/<aa>/<hash>`, holding the time;
markers stay behind after their content is deleted. Object stores have no
conditional delete either: `Delete` copies the content to a tombstone
(`<scope>/.del/<aa>/<hash>`), deletes it, reads the marker again, puts the
content back if a touch raced with it, and removes the tombstone last. The
re-check and the restore run even when the context has ended. Reads and
touches fall back to the tombstone and put the content back, so a `Delete`
interrupted by a crash leaves at worst a tombstone, never a head that
references missing content. Leftover tombstones and markers are not
collected; they only cost storage. Two touches of one object that race can
leave the older time in its marker; commits touch with the current time,
so that matters only if they run more than `Grace` apart. Object stores have no
compare-and-swap, so pair them with `Dir` heads on one host or `SQL` heads
across hosts:

```go
blobs, err := memory.NewObjstoreBlobs(s3store)
st, err := memory.New(blobs, sqlBackend)
```

**SQL** uses `database/sql` and ships no driver: open the `*sql.DB` with any
driver, then create the tables with `CreateTables`, or take the statements
from `Schema`:

```sql
CREATE TABLE IF NOT EXISTS memory_blobs (scope TEXT NOT NULL, sum TEXT NOT NULL, data BLOB NOT NULL, touched_at INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (scope, sum)) STRICT
CREATE TABLE IF NOT EXISTS memory_heads (scope TEXT NOT NULL PRIMARY KEY, rev TEXT NOT NULL) STRICT
```

`CreateTables` does not trust an existing table of the same name: it runs
`Verify`, which returns an error wrapping `ErrSchemaMismatch` when a table
is missing or has other columns. Applications that copy the SQL into their
own migrations call `backend.Verify(ctx)` in a test or at startup. Verify
checks column names only, not types or the unit of stored times.

Versions before this one stored nanoseconds in a column named `touched`.
Migrate an existing database once, before starting the new version:

```sql
ALTER TABLE memory_blobs RENAME COLUMN touched TO touched_at;
UPDATE memory_blobs SET touched_at = touched_at / 1000000;
```

(Use your table prefix instead of `memory_`. SQLite cannot convert an
existing table to `STRICT` in place; a table made by the old version works
unchanged, and a new database gets `STRICT` tables. To convert, create the
new tables, `INSERT ... SELECT` into them and rename.)

`Swap` is `UPDATE ... SET rev = new WHERE scope = ? AND rev = old`, or an
`INSERT` that the primary key rejects when another writer was first.
`Touch` and `Delete` are single conditional statements on the `touched`
column (INTEGER Unix milliseconds; a time is truncated to the millisecond).
`WithSQLDialect` selects placeholders and column types: `DialectSQLite`
(default, and the one the tests run), `DialectPostgres` and `DialectMySQL`
(`VARCHAR(600)` ASCII keys: scopes can be `MaxScopeBytes`, 523 bytes, long).
SQLite uses `INTEGER` and `STRICT` tables; Postgres and MySQL use `BIGINT`
because their `INTEGER` has only 32 bits.
A custom dialect's text type must hold `MaxScopeBytes` bytes; a column that
truncates would mix up collections. `WithSQLTablePrefix` renames the
tables.

## Scopes in backends

Backends key everything by `Scope`. Collections are isolated: `a` and
`a/b` share nothing. Besides a collection's own scope, the store keeps its
maintenance state under the scope plus a final `.gc` segment, which no valid
scope has. Backends must store any scope they are given, refusing only
`""`, `.`, `..` and segments containing `/`.

## Your own backend

Run the conformance suite from your tests with `-race`:

```go
func TestBackend(t *testing.T) {
    memorytest.Run(t, func(t *testing.T) memorytest.Backend {
        t.Helper()
        b := newMyBackend(t) // fresh and empty for every call
        return memorytest.Backend{Blobs: b, Heads: b}
    })
}
```

It checks content storage and isolation, the compare-and-swap under a race of
goroutines, many sessions committing at once through a `Store` with the
retries (a rejected session re-reads and retries until every change lands),
stale writes (rejected with `ErrConflict`, exactly one of N writers from one
base wins), idempotent commits and, when `BlobLister` is implemented,
touch and delete (also racing each other) and maintenance with a commit
bringing content back in the middle of it. Set `Backend.Other` to a second
view of the same storage (a second `Dir` on the root, a second connection
pool) and the race cases spread their workers over both, so cross-process
locking is exercised too.
