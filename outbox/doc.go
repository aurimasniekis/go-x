// Package outbox is a transactional outbox: it records messages in the
// caller's SQL transaction and a relay publishes them afterwards, so a
// message exists if and only if the business change that caused it
// committed.
//
// # Recording
//
// Create the table once with [Install] (table event_outbox, STRICT, times in
// Unix milliseconds; [Verify] checks tables made from [Schema] by hand, and
// [Table], [SchemaFor], [WithTable] and [WithRelayTable] choose another
// name), then call [Enqueue]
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
// after [WithMaxAttempts] failures or when it is older than [WithMaxAge], and
// at once when the [Publisher] returns a [backoff.Permanent] error.
// [Relay.Once] runs one round, for tests and cron-style use.
//
// Delivery is at least once: a crash between a publish and its record
// publishes again, so the [Publisher] passes [Message.ID] on as a
// deduplication key. Ordering is strict: a failed message is retried after its
// backoff and holds back the rows behind it until it publishes or dies, so
// [Relay.Run] tries a destination that is down once per backoff.
//
// # Operating
//
// [Relay.Status] reports pending, retrying, dead and published counts, lag
// and recent failures; [Relay.ListDead] pages through the dead rows;
// [Relay.Requeue] and [Relay.RequeueDead] give them another go;
// [Relay.GiveUp] dead-letters the first pending message by hand, inside the
// caller's transaction, when it holds the others back; [Relay.Purge] deletes rows published or dead-lettered long enough ago ([KeepDead] spares the dead
// ones). Run one relay per
// table: rows are not leased.
//
// Enqueue is safe for concurrent use as far as its Querier is; a [Relay] is
// safe for concurrent use, and serializes its own rounds. The relay
// logs only IDs, subjects, counts and errors, never payloads or headers,
// and nothing without [WithLogger]. Time comes from [WithClock]; tests use
// clock.Fake.
package outbox
