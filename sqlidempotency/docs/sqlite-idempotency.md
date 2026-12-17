---
title: Idempotency in SQLite
weight: 10
summary: Keep humakit Idempotency-Key results in SQLite, with the schema, expiry, purging and multi-process behaviour.
---

## Wire it up

```go
db, err := sqlitedb.Open(ctx, "service.db")
if err != nil { /* ... */ }
if err := sqlidempotency.Install(ctx, db); err != nil { /* ... */ }
store, err := sqlidempotency.New(db)
if err != nil { /* ... */ }
ix := &humakit.Idempotency{Store: store}
```

`Install` is safe to call on every start. If a table of the same name
already exists with other columns it fails with an error wrapping
`sqlitedb.ErrSchemaMismatch` instead of keeping it silently.

## Schema and migrations

The default table is `http_idempotency` (`sqlidempotency.Schema`); every time
is an INTEGER of Unix milliseconds in a column named `*_at`. Use
`WithTable("svc_idempotency")` to rename it, and pass the same option to
`Install`, `Verify` and `New`. `SchemaFor(opts...)` returns the SQL for a
custom name.

A service with its own migrations copies the SQL into one and calls
`sqlidempotency.Verify(ctx, db)` at start to check that the table still has
the expected columns.

## Expiry and purging

`Put` stamps a record with an expiry of now plus the TTL (`WithTTL`, default
24 hours; `WithClock` supplies "now"). `Get` never returns an expired
record, but the row stays until `Purge` deletes it:

```go
go func() {
    for range time.Tick(10 * time.Minute) {
        if _, err := store.Purge(ctx); err != nil { /* log */ }
    }
}()
```

`Purge` deletes in batches of 1000 rows, each in its own write transaction,
so a large backlog never holds the single writer for long.

## Several processes

The table is shared by every process that opens the database file.
`humakit.Idempotency` serializes requests with the same key inside one
process only; two processes that receive the same key at the same moment can
both run the function, and the last result written is the one stored. If that
matters, route a client's retries to one process or make the function itself
idempotent.
