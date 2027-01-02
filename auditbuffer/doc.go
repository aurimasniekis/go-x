// Package auditbuffer stores audit events durably and bounded on the machine
// that records them, and delivers them to a remote audit store later. Use it
// when that store is not local: a local one, such as auditchain, is the
// durable record already.
//
// [New] returns a [Buffer], an audit.Sink over a SQLite database of its own
// that must sync every commit (checked at every write). [Buffer.Write] returns once the event is on
// disk; [Buffer.Run] delivers pending events in order to [To] of another
// sink, or to any outbox.Publisher, at least once and without giving up by
// itself; [Buffer.GiveUp] sets aside an event that holds back the rest, and
// [Buffer.ListDead], [Buffer.Requeue] and [Buffer.Discard] handle dead ones.
// [Buffer.Flush] delivers on demand: to try again at once when the destination
// is back, and for a limited time before the application stops.
// [WithLevel] makes selected writes also wait for the destination.
//
// Events are told apart by ID: never take one from untrusted input (see
// [Buffer.Write]).
//
// The buffer is bounded. A write that does not fit returns [ErrFull] and
// stored events are never overwritten; [WithReserved] keeps part of the room
// for chosen events; after a loss an [ActionGap] event records how many were
// not stored. [Buffer.Status] has the figures to alert on.
//
// The zero Buffer is not usable. A Buffer is safe for concurrent use and has
// nothing to close; its documentation says what happens at shutdown.
package auditbuffer
