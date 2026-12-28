---
title: Operate and test
weight: 20
summary: "Read status and lag, list and requeue dead letters, purge old rows and test with a fake publisher and clock."
---

## Status and lag

`relay.Status(ctx)` returns the counts (`Pending`, `Retrying`, `Dead`,
`Published`), `Lag` (age of the oldest pending message), `LastPublishedAt`,
the relay's since-start counters and up to ten `RecentFailures`. Alert on a
growing `Lag`, and on dead rows nobody decided on: `Dead` includes the messages
given up by hand, counted in `GivenUp`, so alert on a non-zero
`Dead - GivenUp`.

## Dead letters

A dead row stays in the table with its last error until you requeue or purge
it. `relay.ListDead` pages through dead rows, the most recently dead-lettered
first, with their ID, subject, type, attempts, last error, `CreatedAt` and
`DeadAt` (headers and payloads are not read):

```go
var opts outbox.ListDeadOptions // Limit: 100 by default, at most 1000
for {
    page, err := relay.ListDead(ctx, opts)
    if err != nil {
        return err
    }
    for _, m := range page.Messages {
        fmt.Println(m.ID, m.Subject, m.Attempts, m.LastError, m.DeadAt)
    }
    if page.NextCursor == "" {
        break
    }
    opts.Cursor = page.NextCursor
}
```

For a gauge of dead rows use `Status.Dead`. An unusable cursor returns
`ErrInvalidCursor`. A row that dies after the first page was read appears only
in a new listing.

After fixing the cause:

```go
err := relay.Requeue(ctx, id)         // one message; ErrNotFound if it is not dead
n, err := relay.RequeueDead(ctx)      // every dead message
relay.Kick()
```

A requeued row starts again with zero attempts. Its place in the order comes
from its creation time, so it is normally the first again and holds back every
newer message until it publishes or dies. Its age still counts from
enqueue, so one the publisher rejects as permanent is dead-lettered again
unless the cause is fixed, and one older than `WithMaxAge` is dead-lettered again by its next
failure. A requeued row keeps its last error, so it stays in
`Status.RecentFailures` (with zero attempts) until it publishes.

## Give up a message by hand

Delivery is in order, so a message the destination refuses again and again
holds back everything behind it until it reaches its limits.
`relay.GiveUp` dead-letters that one message now, and the relay goes on with
the next. It takes your transaction, so the change and your audit row commit or
roll back together:

```go
err := db.Tx(ctx, "give-up", func(tx *sqlitedb.Tx) error {
    if err := relay.GiveUp(ctx, tx, id, reason); err != nil {
        return err
    }
    _, err := tx.ExecContext(ctx,
        "INSERT INTO audit (who, what, at) VALUES (?, ?, ?)",
        user, "gave up "+id, tx.NowMillis())
    return err
})
```

A `sqlitedb.Tx` wakes the relay after the commit. With a `*sql.Tx`, or with the
writer `*sql.DB`, call `relay.Kick()` once the change is committed.

Only the first pending message (by creation time) can be given up, whether it
is backing off or not. Test the error with `errors.Is`:

| Error | Meaning |
| ----- | ------- |
| `ErrNotPending` | Published, already dead, or no such ID. |
| `ErrNotFirst` | Pending, but another message is ahead of it. |
| `ErrBeingSent` | The relay is sending it now. Try again in a new transaction. |
| `ErrInvalid` | The querier is nil. |

After any error nothing was written. `GiveUp` never waits for a publish: your
transaction holds the write lock the relay needs to record the outcome.

Call `GiveUp` on the relay that sends. Only that value knows what it is
sending, so another `Relay` or process could give up a message during its
publish. An earlier attempt that failed, timed out or was interrupted may still
have reached the destination, so a given-up message may have been delivered.

The reason may be empty, and is cut to 500 bytes. It is kept in the last error
with the latest publish error, for example
`given up: unknown subject; last publish error: broker down`. `ListDead` sets
`Failure.GivenUp`, `Status.GivenUp` counts these rows, and
`Status.RecentFailures` leaves them out. `Requeue` and `RequeueDead` take them
back like any dead row; `Purge` deletes them like any dead row.

## Purge

`relay.Purge(ctx, 7*24*time.Hour)` deletes published and dead rows that were
published or dead-lettered more than that long ago (not enqueued: a row
dead-lettered by `WithMaxAge` keeps its full retention). Pending rows are never deleted. Run it on a schedule.

Pass `outbox.KeepDead()` to delete only published rows and keep dead letters
for inspection, `Status`, `ListDead` and `Requeue`:

```go
n, err := relay.Purge(ctx, 7*24*time.Hour, outbox.KeepDead())
```

Dead rows then stay until you requeue them or purge without `KeepDead`.

## Test

Give the database a fake clock, the relay the same clock and a fake
publisher, and drive rounds with `Once`:

```go
clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
db := sqlitetest.Open(t, sqlitetest.With(sqlitedb.WithClock(clk.Now)))
_ = outbox.Install(ctx, db.Write())
relay, _ := outbox.NewRelay(db.Write(), fake,
    outbox.WithClock(clk), outbox.WithRand(func() float64 { return 0.5 }))
```

`clk.Advance` moves retries and ages; `clk.AwaitWaiters` waits until `Run` is
asleep. The querier of a `sqlitedb.Tx` supplies the enqueue time from the same
clock; a plain `*sql.DB` falls back to the system clock.
