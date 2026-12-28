---
title: Run the relay
weight: 10
summary: "Create the table, enqueue in a transaction, run the relay, and what retries, dead letters and ordering do."
---

## Set up

Create the table with `outbox.Install(ctx, db.Write())` at start-up. It runs
`outbox.Schema` (idempotent, STRICT, SQLite dialect, times in Unix
milliseconds) and fails with `outbox.ErrSchemaMismatch` when a table named
`event_outbox` exists with other columns. An app that keeps the SQL in its own
migrations copies `outbox.Schema` and checks it with `outbox.Verify`. For a
different table name use `outbox.Table(name).Install` and pass the name to
`Enqueue` (`outbox.WithTable(name)`) and `NewRelay`
(`outbox.WithRelayTable(name)`). With `sqlitedb` pass the writer pool,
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
`sqlitedb.Tx` all work. When the message `ID` is empty `evt_` and a lowercase ULID are generated (change it with `outbox.WithIDFunc`); a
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

## Permanent errors

Some failures cannot be fixed by publishing again: an invalid subject, or a
payload over the broker's limit. Mark those with
[backoff.Permanent](https://pkg.go.dev/github.com/aurimasniekis/go-x/backoff#Permanent)
(wrapping the result further is fine):

```go
func (p *publisher) Publish(ctx context.Context, m outbox.Message) error {
    err := p.broker.Send(ctx, m.Subject, m.ID, m.Payload)
    if errors.Is(err, errBadSubject) || errors.Is(err, errTooLarge) {
        return backoff.Permanent(err)
    }
    return err // temporary: retried with backoff
}
```

The relay dead-letters such a message on that attempt, records the error as its
last error and goes on to the messages behind it. Mark only errors that are
about the message itself: an outage or a timeout marked permanent would
dead-letter one message after another.

## Ordering and retries

Delivery is strictly in creation order. The **first failure ends the round**:
the failed row is rescheduled (or dead-lettered) and rows behind it are not
tried, because the destination is probably down. Until the failed row's
backoff has elapsed it holds back every row behind it, even when a kick wakes
the relay; `Run` sleeps until the retry is due, so an outage costs one
attempt per backoff. A message that keeps failing therefore delays everything
behind it until it publishes or dies (at once for a permanent error). An
administrator can also give up that first message with `relay.GiveUp`; see
"Give up a message by hand" in [Operations](operations.md). Once a message is
dead-lettered it no longer blocks anything. A row whose stored headers cannot be decoded (a hand
edit) is dead-lettered without being published.

The `Publisher` must honor its context: the per-call timeout
(`WithTimeout`) works only through it, so a publisher that ignores it can
block the relay.

## One relay per table

Rows are not claimed or leased. Two relays (separate `Relay` values or
processes) read the same rows and publish them twice, although the outcome is
only recorded on rows still pending, so a row is never both published and
dead. Run exactly one `Run` per table; with several processes, elect a
single one. Rounds of one `Relay` are serialized, so calling `Once` while
`Run` is going is safe: it waits for the running round.
