---
title: Running jobs
weight: 10
summary: "Create the table, register handlers, enqueue in a transaction, deduplicate, retry, fail permanently and shut down cleanly."
---

## The table

`jobs.Schema` is the SQL for the `jobs` table and its two indexes. The table
is `STRICT`, `state` has a `CHECK`, and every statement is `IF NOT EXISTS`.
Call `jobs.Install(ctx, db)` at startup, or paste `Schema` into a migration
(for example with [sqlmigrate](../../sqlmigrate)) and call `jobs.Verify(ctx, db)`
afterwards. `Install` and `Verify` fail with `jobs.ErrSchemaMismatch` when a
table of that name exists with other columns or without `STRICT`, and with
`jobs.ErrTableMissing` (`Verify`) when it does not exist. Times are INTEGER
Unix milliseconds.

To use another table name, give the same name to `jobs.WithTable(name)` and to
`jobs.Table(name).Install` (or `jobs.SchemaFor(name)` for a migration; the
indexes are named `<name>_due` and `<name>_dedup`). Job ids are `job_` plus a
lowercase ULID; `jobs.WithIDFunc` supplies your own.
The queries use `?` placeholders, `UPDATE ... RETURNING` and partial
indexes, which SQLite supports; with sqlitedb pass `DB.Write()`, because
claiming and finishing a job are writes.

## Register handlers

```go
runner, _ := jobs.NewRunner(db.Write(),
    jobs.WithConcurrency(4),            // default 4
    jobs.WithPollInterval(5*time.Second), // default 5s
    jobs.WithBackoff(backoff.Policy{Base: 5 * time.Second, Max: time.Hour, Jitter: 0.2}),
    jobs.WithLogger(slog.Default()),
)
runner.Register("send-email", jobs.Spec{MaxAttempts: 5, Timeout: time.Minute}, handle)
```

`Register` must happen before `Run`. A Spec's zero values mean
`DefaultMaxAttempts` (5) and `DefaultTimeout` (5 minutes). The handler's
context ends after the timeout. A runner claims only the kinds it has
registered, so different processes can serve different kinds from one table.

## Enqueue

`runner.Enqueue(ctx, q, kind, payload, opts)` takes a `*sql.Tx` (or any
`jobs.Querier`, such as a sqlitedb `*Tx`), so the job exists only if your
change commits. Pass `nil` to use the runner's database. It returns the job
id and whether it was created. Call `runner.Wake()` after commit to skip the
poll delay.

- `RunAt` delays a job; `MaxAttempts` overrides the kind's limit;
  `CorrelationID` reaches the handler as `Job.CorrelationID`.
- `DedupKey` allows one queued or running job per kind and key. A second
  Enqueue returns the existing id and `created == false`. Once the job
  finishes (succeeded or failed) the key is free again.
- The kind need not be registered in the enqueuing process.

## Outcomes

| Handler returns | Result |
| --------------- | ------ |
| `nil` | job succeeded |
| an error, attempts left | queued again after `Policy.Delay(attempt)`, or the delay of a `backoff.RetryAfter` error |
| an error, no attempts left | job failed; the error text is kept in `last_error` |
| `jobs.Permanent(err)` | job failed at once |
| a panic | recovered, logged with the stack, counted as a failed attempt (`EventPanic`) |

`runner.Get(ctx, id)` returns the stored `Info`. `runner.Purge(ctx, age)`
deletes succeeded and failed jobs older than `age`; run it from
`jobs.Periodic`.

## Observe

`WithObserver` receives an `Event` for each started, succeeded, retried,
failed, panicked, released and lease-lost job; use it for metrics or tests.
It runs on worker goroutines, so keep it fast and concurrency-safe.

## Shut down

When the context given to `Run` ends, no new job is claimed and running
handlers get `WithShutdownTimeout` (default 30s) to finish. After that their
contexts are cancelled; a job cut off this way is queued again at once and the
attempt is not counted. `Run` then returns nil. Pass `WithShutdownTimeout(0)`
to cancel at once.

`Run` returns only after every handler has returned. A handler that ignores
its context is not interrupted, so it blocks `Run`, even with
`WithShutdownTimeout(0)`. Only a handler that returns a `context.Canceled`
error after the cut is queued again for free; any other error, `Permanent`
included, is handled as usual.
