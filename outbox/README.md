# outbox

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/outbox.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/outbox)

Transactional outbox: enqueue messages inside the caller's SQL transaction and relay them through a Publisher with backoff, dead-lettering, kick wake-ups and lag status.

A message is recorded in the same transaction as the business change, so it
exists if and only if that change committed. A relay publishes the rows
afterwards, at least once, with symmetric-jitter backoff, dead-lettering by
attempts and by age, and a wake-up on commit instead of polling. The SQL is
written for SQLite.

## Install

```sh
go get github.com/aurimasniekis/go-x/outbox@latest
```

## Usage

```go
// Once, at start-up or in a migration.
_, err := db.ExecContext(ctx, outbox.Schema)

relay, err := outbox.NewRelay(db, publisher) // publisher implements outbox.Publisher
go relay.Run(ctx)                            // sleeps on Kick and one retry timer

// In the business transaction (a *sql.Tx or a sqlitedb.Tx):
_, err = outbox.Enqueue(ctx, tx, outbox.Message{
    Subject: "orders.created",
    Payload: payload,
}, outbox.WithRelay(relay)) // kicks the relay after the commit (sqlitedb.Tx)
```

The [Publisher](https://pkg.go.dev/github.com/aurimasniekis/go-x/outbox#Publisher)
receives [Message.ID](https://pkg.go.dev/github.com/aurimasniekis/go-x/outbox#Message)
and must use it as a deduplication key: delivery is at least once.

## Guarantees and limits

- **Atomic:** a rolled-back transaction leaves no message and wakes nobody.
- **Ordering:** rows are published strictly in creation order. A failed
  message is retried after its backoff and holds back every row behind it
  until it publishes or is dead-lettered, so an outage costs one attempt per
  backoff, not one per pending row.
- **One relay per table:** rows are not leased. A second relay (another
  Relay value or process) publishes the same rows twice, though it can never
  leave a row both published and dead. Rounds of one Relay are serialized.
- **Dead letters:** a row is dead after `WithMaxAttempts` failures (default 50)
  or when it fails and is older than `WithMaxAge` (default 24 h). Requeue with
  `Relay.Requeue` or `RequeueDead`.
- **Timestamps:** `Enqueue` uses `q.Now()` when the querier has one
  (`sqlitedb.Tx` does) and the system clock otherwise.
- **Logging:** only IDs, subjects, counts and errors; never payloads or headers.

## Guides

- [Relay](docs/relay.md): running, retries, dead letters and ordering.
- [Operations](docs/operations.md): status, lag, requeue, purge and testing.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
