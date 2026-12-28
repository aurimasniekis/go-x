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
// Once, at start-up: creates the event_outbox table, or fails clearly if a
// table of that name has other columns.
err := outbox.Install(ctx, db)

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

It returns an ordinary error for a failure worth retrying, and marks one that
publishing the same message again cannot fix with
[backoff.Permanent](https://pkg.go.dev/github.com/aurimasniekis/go-x/backoff#Permanent),
which dead-letters the message at once:

```go
if len(m.Payload) > maxPayload {
    return backoff.Permanent(errTooLarge)
}
```

## Table, time and verification

`outbox.Install(ctx, db)` creates the table `event_outbox` (STRICT, times in
Unix milliseconds) and its partial indexes, then checks the columns. A table
of that name with other columns, or one that is not STRICT (a database from
before milliseconds), fails with an error wrapping `outbox.ErrSchemaMismatch`
instead of being silently kept. Apps that copy `outbox.Schema` into their own
migrations call `outbox.Verify(ctx, db)` afterwards.

Another table name: `outbox.Table("billing_outbox").Install(ctx, db)`,
`outbox.SchemaFor(name)`, `outbox.WithTable(name)` for `Enqueue` and
`outbox.WithRelayTable(name)` for `NewRelay`.

### Migrating from before milliseconds

Earlier versions used a table named `outbox` with microsecond times and no
STRICT, and generated bare ULIDs (existing rows keep their IDs). Run once
before starting the new version:

```sql
BEGIN;
CREATE TABLE event_outbox (
    id              TEXT    PRIMARY KEY,
    subject         TEXT    NOT NULL,
    type            TEXT    NOT NULL DEFAULT '',
    headers         TEXT    NOT NULL DEFAULT '{}',
    payload         BLOB    NOT NULL,
    created_at      INTEGER NOT NULL,
    next_attempt_at INTEGER NOT NULL,
    attempts        INTEGER NOT NULL DEFAULT 0,
    last_error      TEXT    NOT NULL DEFAULT '',
    published_at    INTEGER,
    dead_at         INTEGER
) STRICT;
INSERT INTO event_outbox
    SELECT id, subject, type, headers, payload, created_at / 1000, next_attempt_at / 1000,
           attempts, last_error, published_at / 1000, dead_at / 1000
    FROM outbox;
DROP TABLE outbox; -- also drops its indexes
COMMIT;
```

Then call `outbox.Install`, which creates the indexes. To keep the old table
name instead, use `outbox.Table("outbox")`, `WithTable("outbox")` and
`WithRelayTable("outbox")`, rebuild it as above under that name and divide the
times by 1000.

## Guarantees and limits

- **Atomic:** a rolled-back transaction leaves no message and wakes nobody.
- **Ordering:** rows are published strictly in creation order. A failed
  message is retried after its backoff and holds back every row behind it
  until it publishes or is dead-lettered, so an outage costs one attempt per
  backoff, not one per pending row.
- **One relay per table:** rows are not leased. A second relay (another
  Relay value or process) publishes the same rows twice, though it can never
  leave a row both published and dead. Rounds of one Relay are serialized.
- **Dead letters:** a row is dead after `WithMaxAttempts` failures (default 50),
  when it fails and is older than `WithMaxAge` (default 24 h), or on the first
  `backoff.Permanent` error from the publisher. List them with
  `Relay.ListDead` (paged), count them with `Relay.Status`, and requeue with
  `Relay.Requeue` or `RequeueDead`. `Purge` with `KeepDead()` keeps them.
- **Giving up by hand:** `Relay.GiveUp` dead-letters the first pending message
  inside your transaction, never one that is being sent. A requeued message
  keeps its place by creation time, so it is normally first again.
- **Timestamps:** `Enqueue` uses `q.Now()` when the querier has one
  (`sqlitedb.Tx` does) and the system clock otherwise. Every time column is
  **Unix milliseconds**.
- **IDs:** a message without an ID gets `evt_` and a lowercase ULID, strictly
  increasing within a process. Supply your own `Message.ID`, or `WithIDFunc`.
- **Logging:** only IDs, subjects, counts and errors; never payloads or headers.

## Guides

- [Relay](docs/relay.md): running, retries, dead letters and ordering.
- [Operations](docs/operations.md): status, lag, dead letters, requeue, giving up, purge and testing.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
