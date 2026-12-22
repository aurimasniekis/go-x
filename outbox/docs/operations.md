---
title: Operate and test
weight: 20
summary: "Read status and lag, list and requeue dead letters, purge old rows and test with a fake publisher and clock."
---

## Status and lag

`relay.Status(ctx)` returns the counts (`Pending`, `Retrying`, `Dead`,
`Published`), `Lag` (age of the oldest pending message), `LastPublishedAt`,
the relay's since-start counters and up to ten `RecentFailures`. Alert on a
growing `Lag` or a non-zero `Dead`.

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

A requeued row starts again with zero attempts. Its age still counts from
enqueue, so one the publisher rejects as permanent is dead-lettered again
unless the cause is fixed, and one older than `WithMaxAge` is dead-lettered again by its next
failure. A requeued row keeps its last error, so it stays in
`Status.RecentFailures` (with zero attempts) until it publishes.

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
