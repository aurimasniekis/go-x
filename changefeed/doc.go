// Package changefeed is a durable, ordered change log that is written in the
// caller's SQL transaction, wakes live readers after commit and serves them
// over Server-Sent Events without losing or silently skipping changes.
//
// A change names a resource (type, id, action, optional scope and version)
// and carries identifiers only: clients re-read the resource through your
// API, which applies authorization again. The log lives in one table whose
// SQL is [Schema] (a STRICT table, times in Unix milliseconds); [Install] runs it and
// checks the result, or put [Schema] in your migrations and call [Verify]. Use
// [Table] and [SchemaFor] for another table name.
// The SQL is SQLite-flavored and is designed for the single-writer pool of
// sqlitedb.
//
// # Writing
//
// [NewRecorder] returns a [Recorder]. [Recorder.Record] inserts one row
// through the caller's transaction (a [Tx]: a [Querier] that also has
// AfterCommit, which sqlitedb.Tx satisfies), so the change commits or rolls
// back with the data it describes. After the commit, and only then, the
// recorder publishes the change on a pubsub bus as a wake-up.
//
// # Reading
//
// [Since], [Oldest] and [Latest] read the log; [Prune] deletes old rows.
// [Handler] is the HTTP endpoint: it replays everything retained after the
// position the client sends (the after query parameter, else Last-Event-ID),
// then follows live changes woken by the bus. Events:
//
//   - change: id is the sequence number, data is the [Change] as JSON.
//   - gap: the client's position is older than the retained log (or from
//     before a restore); data is {"after":N,"oldest":M}. The client must
//     re-list instead of trusting its cache.
//   - position: with live=1 and no position, the newest sequence number
//     (id, and {"seq":N} as data), so the client can resume from it. With
//     within=S too, the stream also replays the changes of the last S seconds:
//     the data is then {"seq":N,"within":S,"latest":M}: N is the position
//     before the first of them and M the newest sequence number at that
//     moment, so changes up to M are replayed and later ones are live. No
//     within in the data means it could not, and the client fetches again.
//     [Handler] has the limits and the rules for clients.
//   - end: sent by the optional [WithGuard] when the stream's authorization
//     stops being valid.
//
// The bus only lowers latency. A subscriber that misses a wake-up loses
// nothing, because every wake-up and every reconnect reads the table.
//
// # Concurrency
//
// A [Recorder] is safe for concurrent use. The package-level read and prune
// functions are safe for concurrent use if the [Querier] is. The handler
// serves any number of concurrent streams. A nil bus disables live wake-ups.
package changefeed
