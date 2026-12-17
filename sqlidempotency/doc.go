// Package sqlidempotency keeps humakit's Idempotency-Key results in SQLite,
// through [sqlitedb], so a replayed request still finds its stored result
// after the process restarts.
//
// [Store] implements humakit.IdempotencyStore (Get and Put over opaque keys)
// and drops in where the in-memory store would go:
//
//	db, _ := sqlitedb.Open(ctx, path)
//	_ = sqlidempotency.Install(ctx, db)
//	store, _ := sqlidempotency.New(db, sqlidempotency.WithTTL(48*time.Hour))
//	ix := &humakit.Idempotency{Store: store}
//
// The module is separate from humakit so that humakit itself stays free of a
// database dependency.
//
// # Schema
//
// [Install] creates the table (STRICT) in one transaction, or copy [Schema]
// into the service's own migrations and check it with [Verify]. The default
// table is http_idempotency; [WithTable] sets another name and [SchemaFor]
// returns the SQL for it. Install fails with an error wrapping
// [sqlitedb.ErrSchemaMismatch] when a table of that name exists with other
// columns, instead of keeping it silently. Times are INTEGER Unix
// milliseconds in columns named *_at.
//
// # Expiry and purging
//
// A record lives for the TTL ([DefaultTTL] unless [WithTTL] says otherwise)
// counted from its Put, measured with [WithClock]. An expired record is never
// returned by Get, but stays in the table until [Store.Purge] deletes it:
// run Purge from a periodic job. Purge deletes in batches of 1000 rows, each
// in its own write transaction.
//
// # Concurrency
//
// A [Store] is safe for concurrent use and by several processes sharing the
// database file. Writes go through the single writer of [sqlitedb.DB], reads
// use its read pool. Serializing requests with the same key is the job of
// humakit.Idempotency, which does it inside one process; Put replaces an
// earlier record of the same key, so racing processes end with the last
// result written.
package sqlidempotency
