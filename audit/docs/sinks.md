---
title: Sinks
weight: 20
summary: "Write events with slog, as plain JSON keys or Elastic Common Schema, keep them in memory for tests, store them yourself, and check a sink with audittest."
---

A [`Sink`](../sink.go) receives completed events from a
[`Recorder`](../recorder.go). It stores what it is given and nothing
else: the recorder has already filled the blanks and checked the event.

## slog

[`NewSlogSink`](../slog.go) writes one record per event through a
`slog.Handler`. Use a JSON handler, and a separate logger (or file) for
audit if your logs and your audit trail are kept for different times:

```go
f, err := os.OpenFile("audit.jsonl", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
if err != nil {
    return err
}
sink := audit.NewSlogSink(slog.New(slog.NewJSONHandler(f, nil)))
```

- The record's time is the event's time, so log lines sort by when the
  action happened.
- Events are written whatever the handler's minimum level: an audit trail
  must not shrink when someone raises the log level. `WithSlogLevel` only
  labels records; `WithSlogMessage` changes the message (default
  `audit`).
- Attributes added with `logger.With` (a service name, an environment)
  appear in every record.

The default layout is one `audit` group with the event's JSON keys:

```json
{"time":"2026-01-02T03:04:05Z","level":"INFO","msg":"audit","audit":{"id":"evt-1","action":"user.login","outcome":"success","actor":{"kind":"user","id":"u-1"}}}
```

## Elastic Common Schema

`WithECS` writes flat, dotted ECS keys instead:

| Event field | ECS key |
| ----------- | ------- |
| (constant `event`) | `event.kind` |
| `ID` | `event.id` |
| `Action` | `event.action` |
| `Outcome` | `event.outcome` (`denied` becomes `failure`, plus `audit.outcome: denied`) |
| `Reason` | `event.reason` |
| `Actor.ID`, `Actor.Name` | `user.id`, `user.name` (`service.id`, `service.name` when `Actor.Kind` is `service` or `system`) |
| `Actor.Kind` | `audit.actor.kind` |
| `Target` | `audit.target.kind`, `audit.target.id`, `audit.target.name` |
| `Meta.RequestID` | `http.request.id` |
| `Meta.CorrelationID` | `audit.correlation_id` |
| `Meta.IP` | `client.ip` |
| `Meta.UserAgent` | `user_agent.original` |
| `Meta.Via` | `audit.via` |
| `Details` | `audit.details` |

Fields ECS has no name for use the custom `audit.` prefix. The time key
stays slog's `time`; rename it to `@timestamp` in the handler's
`ReplaceAttr` if your pipeline expects that.

## Memory, for tests

[`MemorySink`](../sink.go) keeps every event in order; `Events` returns
copies, `Len` counts and `Reset` forgets. It never drops events, so keep
it to tests and examples.

## Several sinks

`Tee(a, b)` writes to every sink in order, tries all of them even when one
fails, and returns the failures joined.

## Your own storage

Two ways, depending on whether the audit row must commit with the change:

- **Same transaction**: call `rec.Prepare(ctx, e)` and insert the returned
  event with your transaction. Prepare applies every default and check of
  `Record` without writing.
- **Separate write**: implement `Sink` (or wrap a function in
  `SinkFunc`). Keep every field as given, copy `Details` if you keep the
  map, and return an error when the event was not stored.
  `Record` passes your sink the request context's values but not its
  cancellation, so a failed or denied event is still stored after the
  client went away. That also means nothing stops a slow database: set your
  own deadline.

```go
func (s *SQLSink) Write(ctx context.Context, e audit.Event) error {
    ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
    defer cancel()
    _, err := s.db.ExecContext(ctx, insertSQL /* , the event's fields */)
    return err
}
```

A table that keeps every field could look like this; keep `details` as
JSON text and the time as UTC:

```sql
CREATE TABLE audit_log (
    id             TEXT PRIMARY KEY,   -- ULID, sorts by time
    at             TIMESTAMP NOT NULL,
    action         TEXT NOT NULL,
    outcome        TEXT NOT NULL,
    reason         TEXT,
    actor_kind     TEXT, actor_id TEXT, actor_name TEXT,
    target_kind    TEXT, target_id TEXT, target_name TEXT,
    request_id     TEXT, correlation_id TEXT, ip TEXT, user_agent TEXT, via TEXT,
    details        TEXT                -- JSON object
);
```

## Writing in the caller's transaction

Implement `TxSink` next to `Sink` so an event commits or rolls back with the
change it describes. It follows the repository's
[transaction convention](../../docs/content/docs/transactions.md): `audit`
declares its own `Querier` (`ExecContext`, `QueryContext`, `QueryRowContext`),
which `*sql.DB`, `*sql.Tx`, `*sql.Conn` and `sqlitedb.Tx` satisfy.

```go
func (s *DBSink) WriteTx(ctx context.Context, q audit.Querier, e audit.Event) error {
    _, err := q.ExecContext(ctx, insertEvent, e.ID, e.Time.UnixMilli(), encode(e))
    return err
}

// Caller side: the audit row is part of the business transaction.
tx, _ := db.BeginTx(ctx, nil)
defer tx.Rollback() //nolint:errcheck // no-op after Commit
// ... business writes on tx ...
if err := rec.RecordTx(ctx, tx, audit.Event{Action: "project.delete"}); err != nil {
    return err
}
return tx.Commit()
```

- `Recorder.RecordTx` completes and checks the event like `Record`, then calls
  `WriteTx`. If the sink has no `WriteTx` it returns `ErrTxUnsupported`; it
  never falls back to a write outside the transaction.
- A sink never begins, commits or rolls back on `q` and does not keep it.
- `MemorySink` implements `WriteTx` for tests and ignores `q` (a nil `q` is
  fine); it records the event at once and a rollback does not remove it.
- `SlogSink` has no `WriteTx`: a log line cannot be undone, so one written for
  a transaction that rolls back would describe something that never happened.
  `RecordTx` with it returns `ErrTxUnsupported`, and so does a `Tee` that
  contains it. Log after commit with `Record` instead.
- `Tee` supports `WriteTx` when every sink does, and writes nothing otherwise.
- `audittest.Run` runs transactional cases for any sink that implements
  `TxSink`, using a fake `Querier`: a sink that ignores `q` must store the
  event, and one that uses `q` must return its errors. Prove real atomicity
  (roll back, assert nothing remains) against your database in your own tests.

## Check a sink with audittest

[`audittest.Run`](../audittest/audittest.go) writes a set of events and
reads them back through a function you give it, field by field: a full
event, a minimal one, quoting and Unicode, nested details, order,
concurrent writes, and a caller changing the details map after the write.

```go
func TestSQLSink(t *testing.T) {
    audittest.Run(t, func(t *testing.T) audittest.Harness {
        db := openTestDB(t)
        return audittest.Harness{
            Sink:          NewSQLSink(db),
            Events:        func(ctx context.Context) ([]audit.Event, error) { return readAll(ctx, db) },
            TimePrecision: time.Millisecond, // the column keeps milliseconds
        }
    })
}
```

Set `Unordered` when your read-back does not return events in write
order. Details are compared by their JSON encoding, so decoding numbers as
`float64` is fine.
