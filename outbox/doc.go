// Package outbox is a transactional outbox: it records messages in the
// caller's SQL transaction and a relay publishes them afterwards, so a
// message exists if and only if the business change that caused it
// committed.
//
// # Recording
//
// Create the table once with [Schema] (SQLite dialect), then call [Enqueue]
// with the open transaction, which satisfies [Querier] (*sql.Tx, *sql.Conn
// and sqlitedb.Tx do). Nothing is sent from inside the transaction. Pass
// [WithRelay] to wake the relay after the commit.
//
// # Relaying
//
// [NewRelay] takes the database and a [Publisher]. [Relay.Run] publishes due
// rows in creation order, sleeps on [Relay.Kick] and one timer for the
// earliest retry (it never polls), backs off failed rows with a
// [backoff.Policy] (symmetric jitter by default) and dead-letters a row
// after [WithMaxAttempts] failures or when it is older than [WithMaxAge].
// [Relay.Once] runs one round, for tests and cron-style use.
//
// Delivery is at least once: a crash between a publish and its record
// publishes again, so the [Publisher] passes [Message.ID] on as a
// deduplication key. Ordering: the first failure ends a round, so a stuck
// message delays the rows behind it until it backs off or dies.
//
// # Operating
//
// [Relay.Status] reports pending, retrying, dead and published counts, lag
// and recent failures; [Relay.Requeue] and [Relay.RequeueDead] give dead
// rows another go; [Relay.Purge] deletes old settled rows. Run one relay per
// table: rows are not leased.
//
// Enqueue is safe for concurrent use as far as its Querier is; a [Relay] is
// safe for concurrent use except that rounds must not overlap. The relay
// logs only IDs, subjects, counts and errors, never payloads or headers,
// and nothing without [WithLogger]. Time comes from [WithClock]; tests use
// clock.Fake.
package outbox
