---
title: Listing and filtering
weight: 15
summary: "Page through events with Store.List, filter by action prefix and channel, and add an index when a filter is slow."
---

`Store.List` returns pages ordered by time, newest first, with an opaque
cursor. `Store.Query` walks the chain by sequence number. Both take the same
filters (in `ListOptions` and `Filter`), and every set filter must match.

```go
opts := auditchain.ListOptions{ActionPrefix: "user.", Via: "http", Limit: 50}
for {
    page, err := store.List(ctx, opts)
    if err != nil {
        return err
    }
    // ... use page.Records ...
    if page.NextCursor == "" {
        break
    }
    opts.Cursor = page.NextCursor // keep the same filters and ordering
}
```

## Action and action prefix

`Action` matches one action exactly. `ActionPrefix` matches every action that
starts with the text: `"user."` selects `user.login` and `user.logout`. The
prefix is literal and compared byte for byte, so case matters and `%` and `_`
are not wildcards. Include the separator: `"user"` also selects `users.list`.

## Numbers in Details

Numbers in `Event.Details` are `float64` by default, so an integer above 2^53
is rounded when read. With the `auditchain.WithUseNumber()` option, `List` and
`Query` return every number, at any depth, as a `json.Number` holding the
stored text. Use `Int64` on it, or `strconv` or `math/big` for values that do
not fit. Code that type-switches on the values must then expect `json.Number`
instead of `float64`. The stored events and their hashes are unaffected.

## Channel

`Via` matches `Meta.Via` exactly, the channel the request arrived through,
such as `"http"`. It is not `Actor.Via` (how the actor authenticated). An
empty `Via` is no filter, so it cannot select events without a channel.

## Indexes

`auditchain.Schema` has no index on the channel: a `Via` filter checks events
one by one until the page is full, which is slow on a large table when the
channel is rare. If that matters, add the index in your own migration:

```sql
CREATE INDEX IF NOT EXISTS audit_events_via ON audit_events (via, at);
```

It is optional, changes no results and is accepted by `auditchain.Verify`.
`ActionPrefix` is a range comparison that can use the existing `action` index.
