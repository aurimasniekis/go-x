package auditchain

import "errors"

// ErrInvalidOption is wrapped by the error [New] returns for an option or
// argument that cannot be used, such as a nil database or a nil clock.
var ErrInvalidOption = errors.New("auditchain: invalid option")

// ErrReservedAction is wrapped by the error [Store.Append], [Store.Write] and
// [Store.WriteTx] return for an event whose Action is [ActionPruned]: only
// [Store.Prune] may record it, because [Store.Verify] trusts such an event
// to back the prune anchor.
var ErrReservedAction = errors.New("auditchain: reserved action")

// ErrDuplicate is wrapped by the error [Store.Append], [Store.Write] and
// [Store.WriteTx] return when the database refuses an event and the same
// event is already stored under its ID, including one appended earlier in the
// same transaction. The same error still satisfies [sqlitedb.IsConstraint],
// and the caller's transaction stays usable. A duplicate sequence number (see
// [Store]) is a constraint error without ErrDuplicate.
//
// The same event means that what the chain stores for it is equal: the time
// to the millisecond (the time zone does not matter), every text field of
// Action, Outcome, Reason, Actor, Target and Meta, and Details as JSON,
// where only the order of object keys, white space and string escapes are
// ignored and numbers are compared by their text. Sealed details are opened
// to compare them. The place in the chain is not compared.
//
// An event sent without a Time gets the clock's time on each attempt, so set
// Time and ID once and send that event again.
//
// An ID whose event [Store.Prune] deleted is no longer stored, so it is
// accepted again, whatever the content.
//
// When the stored event cannot be read or compared (the lookup fails, its
// sealed details do not open, or they are sealed and the Store has no
// sealer), the error wraps the database's error and the cause, and neither
// ErrDuplicate nor [ErrIDReused].
var ErrDuplicate = errors.New("auditchain: duplicate event")

// ErrIDReused is wrapped by the error [Store.Append], [Store.Write] and
// [Store.WriteTx] return when the database refuses an event and a different
// event is stored under its ID (see [ErrDuplicate] for what is compared). The
// new event is not recorded. Sending it again with that ID cannot succeed
// while the stored event is there, and the error does not match ErrDuplicate,
// so a caller that drops duplicates keeps this event. The same error still
// satisfies [sqlitedb.IsConstraint], the caller's transaction stays usable,
// and the message holds no event content.
var ErrIDReused = errors.New("auditchain: event ID reused")
