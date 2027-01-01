// Package auditchain stores audit events in SQLite as a tamper-evident hash
// chain: each event is a row that carries the SHA-256 hash of the row before
// it, so editing, deleting or reordering stored events is found by a walk
// of the chain.
//
// The main entry points:
//
//   - [New] returns a [Store] over a [sqlitedb.DB] and creates its two
//     tables (audit_events, audit_prune; STRICT, times in Unix
//     milliseconds). New fails with [ErrSchemaMismatch] when such a table
//     exists with other columns. [Schema], [Install] and [Verify] serve apps
//     that keep their schema in their own migrations; [WithEventsTable] and
//     [WithPruneTable] choose other names.
//   - [Store.Append] adds an [audit.Event] to the chain in the caller's SQL
//     transaction and returns its sequence number, so the event commits or
//     rolls back with the change it describes. [Store.WriteTx] and
//     [Store.Write] make a Store an [audit.TxSink] and [audit.Sink]: give
//     it to [audit.New] and call Recorder.RecordTx (in the caller's
//     transaction) or Recorder.Record (in one of its own).
//     An event whose ID is already stored is refused with [ErrDuplicate] when
//     it is the same event, which a caller that may deliver an event twice
//     takes as recorded, and with [ErrIDReused] when it is not.
//   - [WithSealer] seals every event's Details with a keyring purpose
//     (kr.Sealer("audit")): the database holds ciphertext, the chain covers
//     the ciphertext and [Store.Verify] needs no key.
//   - [Store.Verify] walks the chain and returns a [Result]: whether it is
//     intact, the first broken sequence number and why, and the head to
//     keep elsewhere.
//   - [Store.Prune] deletes the oldest events but keeps the last deleted
//     event's hash as an anchor, so the rest still verifies, and appends an
//     [ActionPruned] event that records the deletion. [Store.PrunePreview]
//     reports how many events and about how many bytes it would delete,
//     without writing; [Store.Size] measures the whole log the same way.
//     [Store.PruneChecked] is Prune with a function that runs first in each
//     batch's transaction and can stop the cleanup. [Store.PruneMeasured] is
//     PruneChecked that returns a [PruneResult]: the events and bytes this
//     call removed, also when it stops with an error.
//   - [Store.Query] lists events by time, action, channel, actor, target and
//     outcome, opening sealed details when the Store has the sealer.
//   - [Store.List] returns one page at a time, newest first, with an opaque
//     cursor and the same filters, for listings such as an audit page.
//     Both filter by action or action prefix and by channel (Meta.Via).
//   - [WithUseNumber] makes Query and List return the numbers in Details as
//     [encoding/json.Number], so that large integers are exact.
//
// The chain format is this module's own (see the format guide); it is not
// the format of go-spaceman's audit table. A chain proves that stored events
// were not changed in place; it cannot stop someone who can write the whole
// database from rewriting the whole chain, or from removing the newest
// events. Keep the head ([Result.HeadSeq], [Result.HeadHash]) somewhere
// they cannot reach.
//
// A [Store] is safe for concurrent use. The zero Store is not usable; use
// [New]. The package logs nothing and has no global state.
package auditchain
