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
| an error wrapping `auditchain.ErrDuplicate`, and none of those below | counts as delivered |
| an error wrapping `audit.ErrInvalidEvent` or `auditchain.ErrReservedAction`, or marked `backoff.Permanent` | is dead: kept, not retried until `Requeue` |
| any other error, or a panic | is retried, and holds back the events behind it until `GiveUp` |

Delivery is at least once: after a crash or a lost answer the same event is
sent again. The sink must recognise the event ID and either return nil or
`auditchain.ErrDuplicate`.

## Event IDs

The buffer tells two contents apart only while the first is still buffered
(`ErrDuplicate`). Once it is delivered and removed, another event under its ID
is stored and sent. What happens then is up to the destination.

`auditchain` up to 0.10 compares IDs only, so to it a duplicate is "an event
with this ID", whatever the content. The other event is dropped by the chain and
counted as delivered: `Write` returns nil, at level `Delivered` too, and the
chain never holds it.

A later `auditchain` compares the content and answers the other event with an
error that does not wrap `ErrDuplicate`. `To` retries it like any other error,
so it holds back the events behind it until you give it up with `GiveUp`.

Never take an event ID from untrusted input, such as a request header: whoever
chooses it could repeat an old one and keep their own event out of the chain.
Leave `ID` empty to have a unique one generated.

An ID that is not valid UTF-8 is refused, because encoding would make different
ones equal.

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

The same rule for IDs holds: a publisher that deduplicates by ID only drops a
second content under it.

It returns nil only once the destination has accepted the message, treats an
ID it already has as accepted, and marks an error that retrying cannot fix
with `backoff.Permanent`.
