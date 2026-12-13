//go:build !plan9

package health

import (
	"errors"
	"syscall"
)

// isNoSpace reports whether err means the filesystem is full.
func isNoSpace(err error) bool { return errors.Is(err, syscall.ENOSPC) }
