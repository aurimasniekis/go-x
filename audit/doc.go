// Package audit records who did what, to what, with which outcome: a
// storage-neutral audit event, a hook to record it and sinks to write it.
//
// The main entry points:
//
//   - [Event] is one audit record: [Actor], Action, [Target], [Outcome],
//     Reason, time, request [Meta] (request and correlation IDs, client
//     address, user agent, channel) and Details.
//   - [WithActor] and [WithMeta] put the acting identity and request
//     metadata on a context, usually in HTTP middleware.
//   - [Recorder] is the hook application code calls. [Recorder.Record]
//     fills an event's blanks (a ULID, the time, the outcome, the actor and
//     metadata from the context), bounds and filters its details, checks it
//     ([ErrInvalidEvent]) and writes it to a [Sink]. [Recorder.Emit] does
//     the same without an error result, and [Recorder.Prepare] returns the
//     completed event for storing it yourself. [Recorder.RecordTx] writes
//     in the caller's SQL transaction through a [TxSink] (with the module's
//     own [Querier]) and returns [ErrTxUnsupported] for any other sink,
//     including [SlogSink]: a log line cannot be rolled back. [MemorySink]
//     accepts it for tests and records at once.
//   - [Sink] is where events go. [SlogSink] writes them as log records,
//     with the event's JSON keys or with Elastic Common Schema names
//     ([WithECS]). [MemorySink] keeps them for tests. [Tee] and [SinkFunc]
//     combine and adapt sinks. [Actor] has optional Via, Run and Channel
//     fields next to Kind, ID and Name. The audittest package checks that a sink
//     keeps every field.
//
// Events are not hash-chained yet: a tamper-evident chain over stored
// events (canonical JSON, SHA-256 of the previous hash and the record, a
// verifier) is planned as a later addition and will not change [Event].
//
// The zero [Recorder] discards events after checking them, and the zero
// [MemorySink] is ready to use. [Recorder], [MemorySink] and [SlogSink] are
// safe for concurrent use (given safe sinks and handlers). The package has
// no global state and logs nothing unless given a logger ([WithLogger]).
package audit
