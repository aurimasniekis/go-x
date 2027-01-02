---
title: Running a buffer
weight: 1
summary: "Set up the database, size the limits, shut down cleanly, deliver on demand, and know what to alert on."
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
or cannot be stored, a failed commit, a context that ended before the commit
and another event under a stored ID (`ErrDuplicate`).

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
event may be stored. Writing it again with the same ID and content is safe
while it is buffered; for the case that it was delivered meanwhile, set its
`Time` yourself (see [Destinations](destinations.md)).
`Lost` and the gap event include such events.

## Levels

`Stored` (the default) returns once the event is on disk. `Delivered` also
waits for the destination, for at most `WithDeliveryWait` (5 seconds), and
needs `Run` (or a `Flush` that reaches the event in that time).

The answer of a `Delivered` write matches what the database already shows:

| `Write` returns | The event |
| --------------- | --------- |
| nil | the destination accepted it and the buffer recorded that |
| `ErrRefused` (with `ErrNotDelivered`) | is stored as dead: `ListDead`, `Requeue` and `Discard` find it |
| `ErrNotDelivered` alone | is stored, and no answer came in time; the destination may have it |

If the buffer cannot record an acceptance, the write still returns nil, and the
event stays pending and is sent again. If it cannot record a refusal, the write
is not told of it: the event is sent again, and the write returns `ErrRefused`
only once a refusal is recorded within its wait. A refusal that arrives while
`Run` is being stopped may go unrecorded in the same way.

`GiveUp` does not wake a write that waits for the event: it gets
`ErrNotDelivered` when its wait ends.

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
may be reachable again (see [below](#when-the-destination-is-back)).

## An event that holds back the rest

Delivery is retried without an end. An event the destination always fails,
times out or panics on, without refusing it for good, therefore blocks every
event behind it. The signs are `Status.HeadAttempts` and `Status.Oldest`
growing while `HeadID` stays the same. (A destination that ignores its
deadline looks different; see below.)

1. Read `Status.LastError`, and check that the destination accepts other
   events: when it is down, the head fails too, and there is nothing to give up.
2. Call `GiveUp(ctx, status.HeadID, reason)`. It fails with
   `outbox.ErrBeingSent` while the event is on its way; try again.
3. The event is now dead: kept, counted in `Status.Dead` and listed by
   `ListDead` with the reason. Delivery goes on with the next one. An earlier
   attempt may have reached the destination.

## A destination that ignores its deadline

Each call gets a context that ends after 10 seconds. A call that ignores it and
never returns stops delivery altogether:

- `Run` stays in the call, also after its own context ends;
- `Oldest` grows and `HeadID` stays, but `HeadAttempts` does not grow, because
  no attempt ends;
- `GiveUp` of that event returns `outbox.ErrBeingSent` for as long as the call
  lasts, so trying again does not help.

Writes still store events until the buffer is full. To recover:

1. Restart the process. Do not wait for `Run` to return.
2. If the destination would hang on the same event again, call `GiveUp` with
   `Status.HeadID` before you start `Run`: nothing is being sent yet.
3. Fix the publisher so that it returns when its context ends, for instance by
   passing the context to every request it makes.

## Dead events

Dead events are those the destination refused and those given up. They count
against the limits, so enough of them fill the buffer.

- `ListDead` returns them page by page.
- `Requeue` makes all of them pending again.
- `Discard(ctx, id, reason)` deletes one for good. No gap event records it.
  `Status.Discarded` counts it since start; the ID and reason are only in the
  log, so set `WithLogger` and keep what you need from the event first.

`LastError`, here and in `Status`, is the destination's own text and can carry
content of an event.

## Clock changes

Should the clock go back, an event due further ahead than the longest delay of
`WithPolicy` is sent at once, and `Status.Oldest` shows the distance instead of
zero. Events are ordered by the time they were written, so events written after
the step can be sent before older ones.

## Shutdown

A buffer has nothing to close. To deliver what is stored before the
application stops, for a limited time:

1. Stop the writers and let the last `Write` return.
2. Cancel the context of `Run` and wait for it to return. Put a limit on the
   wait if the destination may ignore its context.
3. Call [Flush](../flush.go) with a context that has your limit.
4. Close the database.

```go
stopWriters()
cancelRun()
<-runDone

ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
st, err := buf.Flush(ctx)
if err != nil {
    log.Warn("audit events left for the next start",
        "pending", st.Pending, "dead", st.Dead, "error", err)
}
err = db.Close()
```

`Flush` returns as soon as nothing is pending, a delivery fails or the context
ends. Whatever it did not deliver stays in the file, and the next buffer sends
it at once: nothing is removed to finish in time. `st.Pending` and `st.Dead`
say what is still stored. A nil error means nothing was left pending; dead
events may be.

The limit covers delivery. `Flush` also stores a pending gap event and reads
the status, which are local and are done after the context ended too. A
destination that ignores its context keeps `Flush` waiting (see
[below](#a-destination-that-ignores-its-deadline)).

You may also call `Flush` while `Run` is still running. It first waits for the
round `Run` is in, and `Run` can send again once `Flush` returned, so the
returned figures can be out of date.

Without step 3 delivery just stops; pending events are sent by the next
buffer. An event that was being delivered when `Run` or `Flush` was stopped may
be sent again, so the destination must recognise it. After the database is
closed `Write` returns `ErrNotStored`.

The count of events not stored that no gap event records yet is in memory only.
`Flush` stores it as a gap event when there is room; dead events that fill the
buffer leave none. A restart loses a count that is not stored, as it loses
`Status.Lost`, `Status.Discarded` and the other since-start figures. Export the
metrics before that happens.

## When the destination is back

After a failed delivery `Run` waits, by default for up to 30 seconds. If you
know the destination is reachable again, because a health check passed or a
connection was opened, call `Flush` instead of waiting:

```go
if _, err := buf.Flush(ctx); errors.Is(err, auditbuffer.ErrNotDelivered) {
    // Still failing, or ctx ended. Run keeps retrying.
}
```

- `Flush` delivers by itself, with or without `Run`. They take turns, so no
  event is sent by both at once; two calls of `Flush` take turns too.
- Each call tries a failing event once. A failed try counts in
  `Status.HeadAttempts`, so do not call it in a loop.
- Events are sent oldest first, those written during the call too. Under writes
  that never pause, `Flush` may end only with its context.
- Dead events are not sent; use `Requeue` for them. An event refused for good
  during the call becomes dead, and `Flush` goes on.
- `Flush` does not call the function of `WithObserver`; read the status it
  returns.
- Do not call `Flush` from the destination.

The turns are kept inside one `Buffer`. As for `Run`, use one buffer in one
process for a database.

## What to alert on

Read `Status`, or set `WithObserver`, which `Run` calls after every delivery
round.

| Field | Alert when |
| ----- | ---------- |
| `Lost` grows, `Full` | always |
| `Discarded` grows | always: an event was deleted |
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
