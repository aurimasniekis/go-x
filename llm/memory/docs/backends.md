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
    Delete(ctx context.Context, scope Scope, sum [32]byte) error
}
type Heads interface {
    Head(ctx context.Context, scope Scope) (string, error)
    Swap(ctx context.Context, scope Scope, old, next string) error // ErrHeadMoved
}
```

Note content, snapshots and revisions are all blobs. Only changed files are
new, so keeping history is cheap.

## Shipped backends

| Backend | Blobs | Heads | Use |
| --- | --- | --- | --- |
| `NewMemory()` | yes | yes | tests, ephemeral stores |
| `NewDir(root)` | yes | yes | one host; several processes may share the root |
| `NewObjstoreBlobs(st)` | yes | no | content in local disk or S3 via the objstore module |
| `NewSQL(db)` | yes | yes | several hosts sharing a database |

**Dir** keeps `<root>/<scope>/.blobs/<aa>/<hash>` and `<root>/<scope>/.head`.
It swaps heads under an exclusive file lock with an atomic rename, waiting
while another process holds the lock. The root must be private (0700, owned
by the user) and on a local filesystem, because network filesystems do not
keep file locks.

**objstore** blobs live under `<scope>/.blobs/<aa>/<hash>` and are checked on
put and on read. Object stores have no compare-and-swap, so pair them with
`Dir` heads on one host or `SQL` heads across hosts:

```go
st, err := memory.New(memory.NewObjstoreBlobs(s3store), sqlBackend)
```

**SQL** uses `database/sql` and ships no driver: open the `*sql.DB` with any
driver, then create the tables with `CreateTables`, or take the statements
from `Schema`:

```sql
CREATE TABLE IF NOT EXISTS memory_blobs (scope TEXT NOT NULL, sum TEXT NOT NULL, data BLOB NOT NULL, PRIMARY KEY (scope, sum))
CREATE TABLE IF NOT EXISTS memory_heads (scope TEXT NOT NULL PRIMARY KEY, rev TEXT NOT NULL)
```

`Swap` is `UPDATE ... SET rev = new WHERE scope = ? AND rev = old`, or an
`INSERT` that the primary key rejects when another writer was first.
`WithSQLDialect` selects placeholders and column types: `DialectSQLite`
(default, and the one the tests run), `DialectPostgres` and `DialectMySQL`.
`WithSQLTablePrefix` renames the tables.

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
goroutines, many sessions committing at once through a `Store`, idempotent
commits and, when `BlobLister` is implemented, maintenance.
