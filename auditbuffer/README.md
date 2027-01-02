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
// A caller that has gone must not be able to drop its own audit event.
if err := rec.Record(context.WithoutCancel(ctx), audit.Event{Action: "project.create"}); err != nil {
    return err // not recorded: refuse an operation that must be audited
}
```

An application chooses per operation:

| Mode | How |
| ---- | --- |
| Required | [`WithLevel`](https://pkg.go.dev/github.com/aurimasniekis/go-x/auditbuffer#WithLevel) returns `Delivered`; refuse the operation on an error |
| Buffered | Level `Stored`, the default; refuse the operation on an error |
| Best effort | Ignore the error; events that were not stored are counted in `Status.Lost` |

## Shutdown and delivery on demand

`Flush` delivers what is stored now, without waiting for the delay after a
failure, until nothing is pending, a delivery fails or its context ends. It
works with and without `Run`, and returns the status: what is still stored.
Nothing is removed to finish in time.

```go
// The writers have stopped, and so has Run.
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
st, err := buf.Flush(ctx)
if err != nil {
    log.Printf("%d audit events left for the next start: %v", st.Pending, err)
}
```

## Behaviour

- **Stored** means committed and synced. Writers that arrive together share
  one commit.
- **Time**: an event without one gets the buffer's clock's, so every delivery
  carries the same. Set it yourself if you may write an event again after it
  was delivered.
- **Delivery** is in order and at least once, retried without an end. The
  destination drops duplicates by event ID.
- **Dead events**: one the destination refuses for good is kept as dead. One it
  never accepts holds back the rest until `GiveUp` makes it dead too.
  `ListDead` shows them, `Requeue` sends them again, `Discard` deletes one and
  counts it in `Status.Discarded`.
- **Full**: `Write` returns `ErrFull`. Stored events are never overwritten. A
  reserve keeps room for chosen events. Once there is room again an
  `audit.buffer.gap` event records how many were not stored.

> **Event IDs must not come from untrusted input.** The buffer forgets an event
> once it is delivered, so another event written under the same ID is sent
> again. `auditchain` refuses it, and it is kept as dead. A destination that
> recognises an event by its ID only drops it as a duplicate, and it is reported
> as delivered, also by a `Delivered` write. Leave the ID empty to have one
> generated. [Destinations](docs/destinations.md) has the details.

## Guides

- [Running a buffer](docs/operations.md): setup, limits, shutdown, what to
  alert on and what is not covered.
- [Destinations](docs/destinations.md): other sinks, message brokers,
  duplicates and refusals.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
