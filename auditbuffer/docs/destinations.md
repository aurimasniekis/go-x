---
title: Destinations
weight: 2
summary: "Deliver to another sink or to a message broker, and handle duplicates and refusals."
---

## Another sink

[To](../to.go) delivers to any `audit.Sink` in the same process, such as a
client of your audit service or an `auditchain.Store`:

```go
buf, err := auditbuffer.New(ctx, db, auditbuffer.To(sink))
```

The sink's answer decides what happens to the event:

| The sink returns | The event |
| ---------------- | --------- |
| nil | is delivered and removed |
| an error wrapping `auditchain.ErrDuplicate` | counts as delivered |
| an error wrapping `audit.ErrInvalidEvent` or `auditchain.ErrReservedAction`, or marked `backoff.Permanent` | is dead: kept, not retried until `Requeue` |
| any other error | is retried, and holds back the events behind it |

Delivery is at least once: after a crash or a lost answer the same event is
sent again. The sink must recognise the event ID and either return nil or
`auditchain.ErrDuplicate`. `auditchain` compares IDs only.

An event reaches the sink as its JSON form decoded again: numbers in
`Details` are `json.Number`, which keeps large integers exact, and invalid
UTF-8 has become U+FFFD.

A sink is called with a deadline of 10 seconds and must honour it.

## Any publisher

`New` takes any `outbox.Publisher`, such as one for a message broker. It gets:

- `ID`: the event ID, to use for deduplication;
- `Subject`: `audit.events`, or the value of `WithSubject`;
- `Type`: the event's action;
- `Payload`: the event as JSON.

It returns nil only once the destination has accepted the message, treats an
ID it already has as accepted, and marks an error that retrying cannot fix
with `backoff.Permanent`.
