---
title: Watching changes
weight: 10
summary: "The SSE endpoint: positions, resume with Last-Event-ID, gap events, live=1, filters, heartbeats and the end event."
---

`changefeed.Handler(q, bus, opts...)` is an `http.Handler` that streams the
log as Server-Sent Events. It does no authentication: mount it behind your
middleware and use `WithFilter` for per-change authorization (the filter gets
the request context).

## Positions

The client's position is a sequence number, taken from the first of:

1. the `after` query parameter,
2. the `Last-Event-ID` header,
3. the `lastEventId` query parameter (for clients that cannot set headers).

Browsers' `EventSource` sends `Last-Event-ID` by itself on reconnect, because
every `change` event carries its sequence number as the SSE `id`. No position
means "replay everything retained". A malformed or negative position is a
`400` before the stream starts.

## Fresh clients: live=1

A client that has just loaded its data does not want the history. With
`?live=1` and no position the stream sends one `position` event whose id and
`{"seq":N}` data are the newest sequence number, then only newer changes. The
client resumes from that number if the connection drops.

## Gaps

Retention (`Prune`) deletes old rows. When a client's position is older than
the oldest retained change, the stream first sends

```text
event: gap
data: {"after":12,"oldest":40}
```

and then everything retained. Treat it as "my cache may be stale: re-list the
resource, then keep following". A position beyond the newest change (the
database was restored from a backup) also gets a `gap`, with `oldest` set to
the newest sequence number plus one. Position `0` never gaps, and a fully
pruned log reports a gap to every client that holds a position, which only
costs a re-list.

## Live updates

The handler subscribes to the bus before it reads the table. Each wake-up
makes it read everything after its position in batches (`WithBatch`, default
200) and send the changes the filter allows. The bus is only a nudge: a
dropped wake-up or a client that connects late loses nothing, because the next
wake-up or reconnect reads the table. A nil bus catches up once and then only
sends heartbeats.

Rows committed by another process (a CLI on the same SQLite file) never wake
this process's bus. `WithPollEvery(d)` makes each stream also read the table
every `d` (measured on the `WithStreamClock` clock), so those rows arrive
without a reconnect. It is off by default and works with a nil bus.

Because the recorder publishes from `AfterCommit`, a rolled-back transaction
produces no row and no event, and sequence numbers of rolled-back inserts are
not consumed.

## Heartbeats and ending streams

`WithHeartbeat` (default 30 seconds, non-positive disables) sends SSE comment
lines so proxies keep idle connections open. `WithStreamClock` swaps the clock
for tests.

`WithGuard` runs an `sse.Guard` beside each stream. When its check fails, the
guard sends `end` with `{"reason":"unauthenticated"}`, `"forbidden"` or
`"error"` and the stream closes. Use its `Signal` channel to re-check at once
after a revocation commits.
