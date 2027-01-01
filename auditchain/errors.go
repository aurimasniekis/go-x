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
// [Store.WriteTx] return when the database refuses an event and an event
// with its ID is already stored, including one appended earlier in the same
// transaction. The same error still satisfies [sqlitedb.IsConstraint], and
// the caller's transaction stays usable. A duplicate sequence number (see
// [Store]) is a constraint error without ErrDuplicate.
//
// Only the ID is compared: it does not say that the stored event has the
// same content. An ID whose event [Store.Prune] deleted is no longer stored,
// so it is accepted again. If the ID cannot be looked up after the refusal,
// the error wraps both database errors and not ErrDuplicate.
var ErrDuplicate = errors.New("auditchain: duplicate event")
