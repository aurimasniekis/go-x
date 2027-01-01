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

The setting is checked again in every write: should it be weakened on the
connection, `Write` returns `ErrNotStored` with `ErrNotDurable`.

The table of events is `audit_outbox`, apart from the default table of
`outbox`. `New` refuses a table that holds undelivered rows of another
subject; for the same reason, empty the buffer before you change
`WithSubject`.

`New` runs `PRAGMA quick_check`. If the database is damaged it fails and
leaves the file as it is. Without a buffer, refuse the operations that must be
audited.

An application with its own migrations can copy `Schema` (or the result of
`SchemaFor`) into them and check it with `Verify`.

## Limits

| Option | Default | Limits |
| ------ | ------- | ------ |
| `WithMaxEvents` | 100,000 | pending and dead events |
| `WithMaxBytes` | 256 MiB | the size of those events |
| `WithMaxEventBytes` | 256 KiB | the size of one event |
| `WithReserve` | 10 percent | the share of the first two only `WithReserved` events may use |

The size of an event is its JSON, its ID twice more (the row and the index of
IDs), its action once more and the subject. A larger one than
`WithMaxEventBytes` is refused with `ErrTooLarge` before it is queued, so
`Details` is not the place for documents. A delivery round holds up to 100
events in memory. A reserve that leaves no room for ordinary events is refused
by `New`.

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

## Events that are not stored

An event that `Write` did not store is gone. The buffer counts it in
`Status.Lost` and, once the buffer is empty or has room for ordinary events
again, stores one `audit.buffer.gap` event with the count and the times of the
first and last of them. This covers a full buffer, an event that is too large
or cannot be stored, a failed commit and a context that ended before the
commit.

A client that hangs up ends the context of its request. Pass
`context.WithoutCancel(ctx)` to `Write` or `Record`, so that it cannot drop its
own audit event:

```go
err := rec.Record(context.WithoutCancel(ctx), event)
```

Writers share commits. An event that makes a commit fail does not fail the
others: they are then committed one by one. Should a commit not return at all,
because of a panic or `runtime.Goexit` in it (a `sqlitedb` observer, the clock),
the writers that shared it get `ErrNotStored` with an unknown outcome: the
event may be stored. Writing it again with the same ID and content is safe.
`Lost` and the gap event include such events.

## Levels

`Stored` (the default) returns once the event is on disk. `Delivered` also
waits for the destination, for at most `WithDeliveryWait` (5 seconds), and
needs `Run`.

An `ErrNotDelivered` error does not take the event back: it stays stored and
is sent later. A caller that then refuses the operation leaves a record of
something that did not happen. Record such events as the intent (`Action:
"credential.use.requested"`, say) or record the refusal as a second event.

A `Delivered` write is answered for its own ID and content. With a destination
that compares IDs only, see [Destinations](destinations.md) for what a reused ID
does.

Delivery is in order, so a `Delivered` write waits behind every older pending
event. With a large backlog, or while a retry delay is running (up to 30
seconds by default, see `WithPolicy`), it times out although the destination
may be reachable again.

## An event that holds back the rest

Delivery is retried without an end. An event the destination always fails,
times out or panics on, without refusing it for good, therefore blocks every
event behind it. The signs are `Status.HeadAttempts` and `Status.Oldest`
growing while `HeadID` stays the same.

1. Read `Status.LastError`, and check that the destination accepts other
   events: when it is down, the head fails too, and there is nothing to give up.
2. Call `GiveUp(ctx, status.HeadID, reason)`. It fails with
   `outbox.ErrBeingSent` while the event is on its way; try again.
3. The event is now dead: kept, counted in `Status.Dead` and listed by
   `ListDead` with the reason. Delivery goes on with the next one. An earlier
   attempt may have reached the destination.

## Dead events

Dead events are those the destination refused and those given up. They count
against the limits, so enough of them fill the buffer.

- `ListDead` returns them page by page.
- `Requeue` makes all of them pending again.
- `Discard(ctx, id, reason)` deletes one for good. No gap event records it;
  the log entry is the only trace, so set `WithLogger` and keep what you need
  from the event first.

`LastError`, here and in `Status`, is the destination's own text and can carry
content of an event.

## Clock changes

Should the clock go back, an event due further ahead than the longest delay of
`WithPolicy` is sent at once, and `Status.Oldest` shows the distance instead of
zero. Events are ordered by the time they were written, so events written after
the step can be sent before older ones.

## Shutdown

A buffer has nothing to close:

1. Cancel the context of `Run` and wait for it to return.
2. Stop the writers and let the last `Write` return.
3. Close the database.

`Write` keeps storing after `Run` returned. After the database is closed it
returns `ErrNotStored`. Pending events stay in the file, and the next buffer
sends them at once. An event that was being delivered may be sent again.

The count of events not stored that no gap event records yet is in memory only: a
restart loses it, as do `Status.Lost` and the other since-start figures.
Export the metrics before that happens.

## What to alert on

Read `Status`, or set `WithObserver`, which `Run` calls after every delivery
round.

| Field | Alert when |
| ----- | ---------- |
| `Lost` grows, `Full` | always |
| `Dead` above 0 | always; fix the destination, then `Requeue`, or `Discard` |
| `HeadAttempts` | keeps growing for one `HeadID` |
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
