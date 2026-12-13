# jobs

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/jobs.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/jobs)

Durable SQL job queue with leases, deduplication, retries with backoff and panic recovery, plus a panic-safe Periodic loop.

Jobs live in one table of your SQL database, so they survive restarts and
can be enqueued in the same transaction as the change that needs them.
Workers claim due jobs with an atomic update, hold a lease while they run,
retry failures on a backoff schedule and recover from handler panics.
Delivery is at least once: make handlers idempotent.

## Install

```sh
go get github.com/aurimasniekis/go-x/jobs@latest
```

## Usage

```go
// Once, at startup (or put jobs.Schema in your migrations):
if err := jobs.Install(ctx, db.Write()); err != nil { ... }

runner, err := jobs.NewRunner(db.Write(), jobs.WithConcurrency(4))
if err != nil { ... }

runner.Register("send-email", jobs.Spec{MaxAttempts: 5, Timeout: time.Minute},
    func(ctx context.Context, job jobs.Job) error {
        return send(ctx, job.Payload) // error: retried with backoff
        // jobs.Permanent(err): fail at once
    })

// Producer: inside the transaction that changes your data.
_, _, err = runner.Enqueue(ctx, tx, "send-email", payload,
    jobs.EnqueueOptions{DedupKey: "user-42"})
// after commit:
runner.Wake()

go runner.Run(ctx) // returns nil after ctx ends and handlers drained

// Housekeeping that must not die on a panic:
go jobs.Periodic(ctx, "purge", time.Hour, func(ctx context.Context) error {
    _, err := runner.Purge(ctx, 7*24*time.Hour)
    return err
})
```

The SQL is SQLite-flavoured and designed for the single-writer pool of
[sqlitedb](../sqlitedb/); pass `DB.Write()` to `NewRunner`. The module
imports no SQL driver. Its time source is the small `jobs.Clock` interface,
which the `clock` module's clocks satisfy.

## Guides

- [Running jobs](docs/running.md): schema, handlers, enqueueing, retries,
  deduplication and shutdown.
- [Leases and crashes](docs/leases.md): what happens when a worker dies.
- [Periodic work](docs/periodic.md): recurring functions with panic recovery.
- [Testing](docs/testing.md): a fake clock and event-driven tests.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
