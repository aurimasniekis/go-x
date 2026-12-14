---
title: Run the relay
weight: 10
summary: "Create the table, enqueue in a transaction, run the relay, and what retries, dead letters and ordering do."
---

## Set up

Create the table with `outbox.Schema` (idempotent, SQLite dialect) at
start-up or inside a migration. With `sqlitedb` pass the writer pool,
`db.Write()`, to `NewRelay`.

## Enqueue in the caller's transaction

```go
err := db.Tx(ctx, "place-order", func(tx *sqlitedb.Tx) error {
    if err := insertOrder(ctx, tx, order); err != nil {
        return err
    }
    _, err := outbox.Enqueue(ctx, tx, outbox.Message{
        Subject: "orders.created", Type: "order", Payload: body,
    }, outbox.WithRelay(relay))
    return err
})
```

`Enqueue` takes the module's own `Querier`, so a `*sql.Tx`, `*sql.Conn` or
`sqlitedb.Tx` all work. When the message `ID` is empty a ULID is generated; a
caller-supplied ID that already exists returns `ErrDuplicate`.
`WithRelay` registers `relay.Kick` through `AfterCommit`, which `sqlitedb.Tx`
has; with a plain `*sql.Tx` call `relay.Kick()` yourself after `Commit`.
Rollback runs no hook, so nothing is published and nothing wakes.

## Publish

```go
relay, err := outbox.NewRelay(db.Write(), publisher,
    outbox.WithMaxAttempts(20),
    outbox.WithMaxAge(6*time.Hour),
    outbox.WithLogger(logger))
err = relay.Run(ctx) // returns ctx's error when ctx ends
```

`Run` drains what is due, then waits for a kick, the earliest retry or
cancellation. It never polls. Defaults: backoff 1 s doubling to 5 min with
symmetric jitter 0.5 (`WithPolicy`), 50 attempts, 24 h, batch 100, 10 s per
publish.

Delivery is **at least once**. A crash between the publish and the record, or
a lost acknowledgement, publishes the message again, so the `Publisher` must
pass `Message.ID` to the broker as a deduplication key. A publisher that
panics is recovered and counted as a failure.

## Ordering and retries

Rows are read in creation order. The **first failure ends the round**: the
failed row is rescheduled (or dead-lettered) and rows behind it are not tried
in that round, because the destination is probably down. A message that keeps
failing therefore delays everything behind it until its backoff puts it
behind later rows, or it dies. Once a message is dead-lettered it no longer
blocks anything.

## One relay per table

Rows are not claimed or leased. Two relays, or two overlapping `Once`
calls, read the same rows and publish them twice. Run exactly one `Run` per
table; with several processes, elect a single one.
