---
title: Tickets
weight: 20
summary: "What a ticket is bound to, how long it lives, several processes and writing a ticket store."
---

A ticket is `ticket.` followed by 256 random bits. It admits one WebSocket,
once, and only together with the session it was issued to.

## Binding and lifetime

`Issue` binds the ticket to a `Subject`: user, session and resource.
`Accept` redeems it for the subject of the socket request. Any mismatch is
refused and uses the ticket up. It expires after 30 seconds
(`WithTicketTTL`, 1 second to 5 minutes).

No other refusal of `Accept` touches the ticket: a request that is refused
for its origin, a limit or a failed session check leaves it usable.

## The in-memory store

It holds 10,000 tickets, 16 per session. A session's 17th ticket replaces its
oldest, so one user cannot fill the store and a reloading tab never locks
itself out. Expired tickets are dropped when room is needed; nothing runs in
the background. Put a rate limit in front of the ticket route.

## Several processes

The ticket request and the socket request must reach the same store. With
more than one process, either route both to the same process or give
`NewTickets` a shared store with `WithTicketStore`.

A store keeps only the SHA-256 digest of each ticket, so its contents admit
nobody. `Take` must delete and return a record in one atomic step, also
across processes; in SQL, a `DELETE ... RETURNING`. Check an implementation
with `wsservertest.Run`:

```go
func TestStore(t *testing.T) {
    wsservertest.Run(t, func(t *testing.T) wsserver.TicketStore {
        return newStore(t)
    })
}
```

A store must also delete the expired tickets that nobody redeemed, for example
on each `Put` or from a periodic job, or they pile up. And it must limit the
tickets of one session, as the in-memory store does, so that one signed-in
user cannot fill it; return `ErrTooManyTickets` or drop the oldest.

A store's errors turn into a 503 response. Do not put digests or session IDs
into them.
