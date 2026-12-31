---
title: Sending
weight: 40
summary: "Priorities, queue bounds, message size, and how a terminal and a log view use them."
---

`Send` and `TrySend` copy the message into a queue and return. A nil error
means queued, not delivered.

## Priorities

`Control` messages pass queued `Bulk` messages. Within one priority the order
is first in, first out; between priorities there is none. So that bulk data
still moves, one bulk message goes out after 16 control messages in a row.

A message that must come after all output, such as "process exited", has to
be `Bulk`.

A control message still waits for the bulk message being written and for the
bytes already in the socket or a proxy. Keep bulk messages at 16 to 32 KiB.
The module sets a send buffer of 64 KiB for the same reason; a larger one
(`WithSendBuffer`) buys throughput over long round trips at the price of
latency for control.

## Slow links

A message is written only when the socket takes it, behind what is already
buffered, and a pong waits behind the same bytes. So the send buffer size
divided by the speed of the slowest link you serve must stay well below both
the write timeout (30 seconds, `WithWriteTimeout`) and the ping timeout
(10 seconds, `WithPing`). Otherwise a healthy peer that reads steadily but
slowly is cut. The system may allocate more than the size asked for (Linux
doubles it), and a proxy adds its own buffers. When you raise the buffer,
check this again.

## Bounds

| Priority | Messages | Bytes | Option |
| -------- | -------- | ----- | ------ |
| Control | 256 | 256 KiB | `WithControlQueue` |
| Bulk | 1024 | 1 MiB | `WithBulkQueue` |

The message being written counts until its write returns. A message larger
than its whole queue is refused with `ErrMessageTooLarge`.

When a queue is full, `Send` waits and `TrySend` returns `ErrQueueFull`. A
peer that does not take a message within the write timeout is cut, whether
it reads nothing or only too slowly; see [slow links](#slow-links).

## A terminal and a log view

| Need | Terminal | Log view |
| ---- | -------- | -------- |
| Output | `Send(Bulk, Binary)`, waits, so the process is slowed | `TrySend(Bulk, Text)`, count what is dropped |
| Status, resize, "N lines dropped" | `Control` | `Control` |
| Input | loop on `Read` | loop on `Read`, for filters or to discard |
| End | exit message as `Bulk`, then `Close` | the same |

Give what feeds the socket a context from `Conn.Context`, which ends with the
connection:

```go
ctx, cancel := conn.Context(r.Context())
defer cancel()
lines := follow(ctx)
```

## Read, even when the page says nothing

Call `Read` in a loop, and discard what you do not need. A message that
nobody reads stays pending; while it does, a missing pong proves nothing, and
a dead peer is found only by the write timeout or the session check. A
handler that never calls `Read` works as long as the page never sends.

A canceled context ends a `Read`, not the connection.
