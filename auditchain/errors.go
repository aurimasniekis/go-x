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
