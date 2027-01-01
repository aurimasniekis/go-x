# auditbuffer

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auditbuffer.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auditbuffer)

Durable bounded local buffer for audit events: stored and synced to SQLite
before Write returns, delivered to a remote audit sink later, with a reserve,
gap events and an optional wait for delivery.

Use it when the audit store is remote. If it is local, no buffer is needed:
[auditchain](../auditchain) is the durable record itself.

## Install

```sh
go get github.com/aurimasniekis/go-x/auditbuffer@latest
```

## Usage

The buffer needs a database of its own that syncs every commit:

```go
db, err := sqlitedb.Open(ctx, "audit-buffer.db",
    sqlitedb.WithSynchronous(sqlitedb.SynchronousFull), // required
    sqlitedb.WithLock())                                // one process
if err != nil {
    return err
}
buf, err := auditbuffer.New(ctx, db, auditbuffer.To(remoteSink))
if err != nil {
    return err
}
go func() { _ = buf.Run(ctx) }() // delivers until ctx ends

rec := audit.New(buf)
if err := rec.Record(ctx, audit.Event{Action: "project.create"}); err != nil {
    return err // not recorded: refuse an operation that must be audited
}
```

An application chooses per operation:

| Mode | How |
| ---- | --- |
| Required | [`WithLevel`](https://pkg.go.dev/github.com/aurimasniekis/go-x/auditbuffer#WithLevel) returns `Delivered`; refuse the operation on an error |
| Buffered | Level `Stored`, the default; refuse the operation on an error |
| Best effort | Ignore the error; refused events are counted in `Status.Lost` |

## Behaviour

- **Stored** means committed and synced. Writers that arrive together share
  one commit.
- **Delivery** is in order and at least once, retried without an end. The
  destination drops duplicates by event ID. An event it refuses for good is
  kept as dead until `Requeue`.
- **Full**: `Write` returns `ErrFull`. Stored events are never overwritten. A
  reserve keeps room for chosen events. Once there is room again an
  `audit.buffer.gap` event records how many were refused.

## Guides

- [Running a buffer](docs/operations.md): setup, limits, shutdown, what to
  alert on and what is not covered.
- [Destinations](docs/destinations.md): other sinks, message brokers,
  duplicates and refusals.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
