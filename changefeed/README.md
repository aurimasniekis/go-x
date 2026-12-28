# changefeed

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/changefeed.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/changefeed)

Durable ordered change log written in the caller's SQL transaction, with a post-commit wake and a gap-aware Server-Sent Events watch endpoint.

A change row (resource type, id, action, optional scope and version) is
inserted in the same transaction as the change it describes. After the
commit, a [pubsub](../pubsub/) bus wakes open streams, which read the
table, so a slow or reconnecting client misses nothing that is still
retained and sees an explicit `gap` event for anything pruned.

## Install

```sh
go get github.com/aurimasniekis/go-x/changefeed@latest
```

## Usage

```go
// Once, at startup (or put changefeed.Schema in your migrations and call
// changefeed.Verify afterwards):
if err := changefeed.Install(ctx, db.Write()); err != nil { ... }

bus := pubsub.New[changefeed.Change]()
rec := changefeed.NewRecorder(bus)

// Writer: inside the transaction that changes your data.
err := db.Tx(ctx, "update-doc", func(tx *sqlitedb.Tx) error {
    // ... UPDATE the document ...
    _, err := rec.Record(ctx, tx, changefeed.Change{
        Type: "doc", ID: "d1", Action: changefeed.Updated, Version: 4,
    })
    return err
}) // after commit, and only then, the bus is woken

// Reader: mount behind your authentication middleware.
mux.Handle("GET /watch", changefeed.Handler(db.Read(), bus,
    changefeed.WithFilter(func(ctx context.Context, c changefeed.Change) bool {
        return allowed(ctx, c) // per-change authorization
    })))

// Housekeeping: keep the newest week, however you pick the cut-off.
n, err := changefeed.Prune(ctx, db.Write(), cutoffSeq)
```

`rec.Record` takes a `changefeed.Tx`: a `Querier` that also has
`AfterCommit(func())`, which `sqlitedb.Tx` satisfies. See the
[transaction convention](https://aurimasniekis.github.io/go-x/docs/transactions/).

## Table, time and verification

The default table is `changes`; `changefeed.Schema` creates it as a `STRICT`
table whose `at` column is **Unix milliseconds**. `Install` runs the schema
and then checks it: if a table of that name already exists with other
columns, or without `STRICT`, it fails with an error wrapping
`changefeed.ErrSchemaMismatch` and changes nothing. Apps that copy the SQL
into their own migrations call `changefeed.Verify(ctx, db.Read())` afterwards.

For another table name use `changefeed.Table("order_changes")` (its methods
`Install`, `Verify`, `Since`, `Oldest`, `Latest`, `Prune`), `changefeed.SchemaFor(name)`
for the SQL, `changefeed.WithTable(name)` for the recorder and
`changefeed.WithStreamTable(name)` for the handler.

### Writers in other processes

`Handler` is woken by the in-process bus, so rows committed by another
process (a CLI on the same SQLite file) do not reach open streams on their
own. Add `changefeed.WithPollEvery(d)`: the stream also reads the table every
`d`.

### Migrating from before milliseconds

Earlier versions stored microseconds in a non-STRICT table, which `Install`
now refuses. Migrate once, before starting the new version (SQLite rebuilds
the table because STRICT cannot be added in place):

```sql
BEGIN;
CREATE TABLE changes_new (
    seq     INTEGER PRIMARY KEY AUTOINCREMENT,
    at      INTEGER NOT NULL,
    scope   TEXT    NOT NULL DEFAULT '',
    type    TEXT    NOT NULL,
    id      TEXT    NOT NULL,
    action  TEXT    NOT NULL,
    version INTEGER NOT NULL DEFAULT 0
) STRICT;
INSERT INTO changes_new (seq, at, scope, type, id, action, version)
    SELECT seq, at / 1000, scope, type, id, action, version FROM changes;
UPDATE sqlite_sequence SET seq = (SELECT seq FROM sqlite_sequence WHERE name = 'changes')
    WHERE name = 'changes_new';
DROP TABLE changes;
ALTER TABLE changes_new RENAME TO changes;
COMMIT;
```

For a custom table name, replace `changes` and `changes_new` accordingly.

## The stream

`GET` the handler with `?after=<seq>` or a `Last-Event-ID` header (what
`EventSource` sends on reconnect). Events:

- `change`: the change as JSON, with its sequence number as the SSE id.
- `gap`: `{"after":N,"oldest":M}`. Pruning outran the client; it must re-list.
- `position`: `{"seq":N}`. With `live=1` and no position: start at the newest change.
  With `within=S` covered: `{"seq":N,"within":S,"latest":M}`, and the changes after
  N follow: up to M replayed, later ones live.
- `end`: `{"reason":"..."}`. The optional guard found the stream no longer authorized.

### Changes made while the page loaded

A page that fetches its data and then opens the stream with `live=1` misses a
change committed in between. Add `within=<seconds>` (how long ago the first
request began, plus a margin) to have the changes of those seconds replayed:

```js
const started = performance.now();
const data = await load();
const within = Math.ceil((performance.now() - started) / 1000) + 10;
const es = new EventSource(`/watch?live=1&within=${within}`);
let latest; // a change with a higher seq is new, not a replayed one
es.addEventListener("position", (e) => {
  // No "within": the server could not replay that far, so fetch again.
  // (A reconnect sends the last id, resumes and gets no "position".)
  const at = JSON.parse(e.data);
  if (at.within === undefined) reload();
  latest = at.latest ?? at.seq;
});
```

The server covers at most 300 seconds and 1000 changes, and only as far back
as the log reaches. The
[watching guide](https://aurimasniekis.github.io/go-x/modules/changefeed/watching/)
has the rules for clients, and the exact way without a clock (`after=`).

The module needs SQLite-flavored SQL and is tested with
[sqlitedb](../sqlitedb/). Read the guides for the details, and the
[API reference](https://pkg.go.dev/github.com/aurimasniekis/go-x/changefeed).
