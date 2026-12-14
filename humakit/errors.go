package humakit

import "errors"

// ErrInvalidOption is returned, wrapped, by constructors given an invalid
// option; test for it with [errors.Is].
var ErrInvalidOption = errors.New("humakit: invalid option")
