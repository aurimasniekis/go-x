//go:build !linux

package probe

import "errors"

var errUnsupported = errors.New("probe: this check needs Linux")

// openSocket cannot tell anything on this system.
func openSocket(Kind, bool) error { return errUnsupported }
