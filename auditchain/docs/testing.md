---
title: Testing
weight: 40
summary: "Run the audit conformance suite against the Store, tamper with rows to test your checks, and keep tests offline."
---

The module's own tests run `audittest.Run` against a Store on a throwaway
`sqlitetest.Open` database, with and without a sealer. Do the same for code that
wraps a Store:

```go
audittest.Run(t, func(t *testing.T) audittest.Harness {
    db := sqlitetest.Open(t)
    store, _ := auditchain.New(t.Context(), db)
    return audittest.Harness{
        Sink:          store,
        TimePrecision: time.Microsecond, // the Store keeps microseconds
        Events: func(ctx context.Context) ([]audit.Event, error) {
            recs, err := store.Query(ctx, auditchain.Filter{})
            ...
        },
    }
})
```

The suite's transactional cases use a fake querier that has no rows; a Store
that reads the chain head through the querier fails them by design, so hide
`WriteTx` (wrap the Store in a type that has only `Write`) for that suite and
test the transactional path against a real database, as this module does.

To test that your monitoring notices tampering, change rows with plain SQL
through `db.Write()` and check `Verify`:

```go
_, _ = db.Write().ExecContext(ctx, "UPDATE auditchain_events SET actor_id = 'x' WHERE seq = 2")
res, _ := store.Verify(ctx)
// res.OK == false, res.BrokenAt == 2
```

Use `WithClock` for a fixed clock and give events explicit IDs and times when
you need stable output; nothing here sleeps or needs the network.
