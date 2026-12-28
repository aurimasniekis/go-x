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
client resumes from that number if the connection drops. With `within` too
(below), the stream replays the last seconds first.

## Changes made while the page loaded

A page that fetches its data and then opens the stream with `live=1` misses a
change committed between the two, because the stream starts at the newest one.
The page can ask for the changes of the last seconds too:

```text
GET /watch?live=1&within=15
```

`within` is a whole number of seconds: how long ago the page's first request
began, plus a margin. It counts only with `live=1` and no position; a position
(`after` or `Last-Event-ID`) wins, so a reconnecting `EventSource` resumes
normally. When it counts, a malformed or negative value is a `400`.

When the request is covered, the stream sends

```text
event: position
id: 41
data: {"seq":41,"within":15,"latest":44}
```

then the changes after 41, then live ones. `latest` is the newest sequence
number at that moment: changes up to it are replayed, later ones are live. It
equals `seq` when there is nothing to replay. `seq` is the position **before**
the first replayed change, not the newest one, so a client that loses the
connection right after it still gets every replayed change on reconnect.

It is not covered when:

- `within` is above 300 seconds;
- more than 1000 changes were recorded in that time (fetching again is cheaper
  than that replay);
- the log does not reach back that far: it was pruned inside that time, or it
  is empty (which may also mean pruned).

Then the event is `{"seq":N}` with the newest number and no `within`, and the
stream goes on live. No `gap` is sent. A server with an older version of this
module answers the same way, so a client needs one rule: **no `within` in
`position`, fetch again**.

### Rules for clients

- To show a message for a live change only, compare the change's `seq` with
  `latest`: above it is new. Do not wait for `latest` itself to arrive,
  because the filter may hide it.
- A reconnect sends no `position`, so keep the first `latest`: a change after
  it that was missed while disconnected is new to the page.
- Replayed changes may already be in the fetched data. That is harmless, since
  clients re-read the resource a change names.
- A change's `at` is when `Record` ran, before the commit. The margin has to
  cover the longest write transaction, and a clock that jumps on the server can
  hide a change. `WithStreamClock` supplies "now" for `within`, so it must
  follow the same time as the recorder's `WithClock`.
- `EventSource` repeats the same URL when it reconnects. If the connection
  failed before the first `position`, the old `within` is too short by then:
  open a new `EventSource` with a new value.
- A filtered change is not replayed, as it is not sent live.

### The exact way

No clock is needed when the server that renders the page reads `Latest`
**before** it reads the page's data and sends that number along. The page then
opens the stream with `after=<number>`. A change committed during the read may
arrive although the data already has it, but none is missed. Note that
`after=0` (an empty log at that moment) replays the whole retained log.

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
