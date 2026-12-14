package auditchain

import "errors"

// ErrInvalidOption is wrapped by the error [New] returns for an option or
// argument that cannot be used, such as a nil database or a nil clock.
var ErrInvalidOption = errors.New("auditchain: invalid option")
