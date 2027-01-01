---
title: Running a buffer
weight: 1
summary: "Set up the database, size the limits, shut down cleanly, and know what to alert on."
---

## The database

Give the buffer a file of its own on a local disk:

```go
db, err := sqlitedb.Open(ctx, path,
    sqlitedb.WithSynchronous(sqlitedb.SynchronousFull),
    sqlitedb.WithLock())
```

[New](../auditbuffer.go) refuses a weaker `synchronous` setting with
`ErrNotDurable`, because the default, `NORMAL`, can lose the last commits on
power loss. `WithLock` stops a second process from opening the same file: two
buffers would send every event twice. The events are stored as plain JSON;
`sqlitedb` creates the file readable by its owner only.

`New` runs `PRAGMA quick_check`. If the database is damaged it fails and
leaves the file as it is. Without a buffer, refuse the operations that must be
audited.

An application with its own migrations can copy `Schema` (or the result of
`SchemaFor`) into them and check it with `Verify`.

## Limits

| Option | Default | Counts |
| ------ | ------- | ------ |
| `WithMaxEvents` | 100,000 | pending and dead events |
| `WithMaxBytes` | 256 MiB | the JSON of those events |
| `WithReserve` | 10 percent | the share of both only `WithReserved` events may use |

The file is larger than `WithMaxBytes`: rows have other columns and indexes,
and SQLite reuses the space of deleted rows without returning it to the file
system at once. As a backstop the buffer also limits the database's page
count, well above these figures.

```go
buf, err := auditbuffer.New(ctx, db, to,
    auditbuffer.WithReserved(func(e audit.Event) bool {
        return strings.HasPrefix(e.Action, "credential.") || strings.HasPrefix(e.Action, "user.")
    }))
```

Without `WithReserved` the reserve stays unused; `WithReserve(0)` gives it to
everything.

A refused event is gone. The buffer counts it and, once the buffer is empty or
has room for ordinary events again, stores one
`audit.buffer.gap` event with the count and the times of the first and last
refusal.

## Levels

`Stored` (the default) returns once the event is on disk. `Delivered` also
waits for the destination, for at most `WithDeliveryWait` (5 seconds), and
needs `Run`.

An `ErrNotDelivered` error does not take the event back: it stays stored and
is sent later. A caller that then refuses the operation leaves a record of
something that did not happen. Record such events as the intent (`Action:
"credential.use.requested"`, say) or record the refusal as a second event.

Delivery is in order, so a `Delivered` write waits behind every older pending
event. With a large backlog, or while a retry delay is running (up to 30
seconds by default, see `WithPolicy`), it times out although the destination
may be reachable again.

## Shutdown

A buffer has nothing to close:

1. Cancel the context of `Run` and wait for it to return.
2. Stop the writers and let the last `Write` return.
3. Close the database.

`Write` keeps storing after `Run` returned. After the database is closed it
returns `ErrNotStored`. Pending events stay in the file, and the next buffer
sends them at once. An event that was being delivered may be sent again.

The count of refused events that no gap event records yet is in memory only: a
restart loses it, as do `Status.Lost` and the other since-start figures.
Export the metrics before that happens.

## What to alert on

Read `Status`, or set `WithObserver`, which `Run` calls after every delivery
round.

| Field | Alert when |
| ----- | ---------- |
| `Lost` grows, `Full` | always |
| `Dead` above 0 | always; fix the destination, then `Requeue` |
| `Oldest` | above a few minutes |
| `PendingBytes` against `WithMaxBytes` | above half |

## What is not covered

- The tests kill the writing process. They do not cut power: surviving that
  rests on SQLite with `synchronous=FULL` and on a disk that honours a sync.
  On macOS a sync does not flush the drive's cache unless SQLite's
  `fullfsync` pragma is on:
  `sqlitedb.WithPragma("PRAGMA fullfsync = ON")`.
- Losing the disk loses what was not delivered.
- The buffer does not make events tamper-evident or encrypt them.
- Writes and delivery share one writer connection, and recording each delivery
  is a synced update of its own.
