package fsguard

import (
	"errors"
	"fmt"
)

var (
	// ErrLocked is matched (errors.Is) by the error [AcquireLock] returns
	// when another holder has the lock. Use errors.As with [*LockedError]
	// for the holder's PID.
	ErrLocked = errors.New("fsguard: locked by another process")

	// ErrNetworkFS is wrapped by the error [CheckLocal] returns for a
	// directory on a network or shared filesystem.
	ErrNetworkFS = errors.New("fsguard: network filesystem")

	// ErrNotPrivate is wrapped by the error [CheckPrivate] and [PrepareDir]
	// return for a path accessible to group or others, or owned by another
	// user.
	ErrNotPrivate = errors.New("fsguard: path is not private")

	// ErrInvalidPath is wrapped by the error [PrepareDir] returns for a
	// subdirectory that is empty, absolute or leaves the directory, and for
	// a path that exists but is not a directory.
	ErrInvalidPath = errors.New("fsguard: invalid path")

	// ErrUnsupported is returned by [AcquireLock] on systems without flock.
	ErrUnsupported = errors.New("fsguard: unsupported on this platform")
)

// LockedError is the error [AcquireLock] returns when another holder owns the
// lock. It matches [ErrLocked] with errors.Is.
type LockedError struct {
	// Path is the lock file.
	Path string
	// PID is the holder's process ID, or 0 when the lock file does not
	// contain one yet (the holder is between locking and writing it).
	PID int
}

// Error implements error.
func (e *LockedError) Error() string {
	if e.PID > 0 {
		return fmt.Sprintf("fsguard: %s is locked by process %d", e.Path, e.PID)
	}
	return fmt.Sprintf("fsguard: %s is locked by another process (PID unknown)", e.Path)
}

// Is reports whether target is [ErrLocked].
func (e *LockedError) Is(target error) bool { return target == ErrLocked }
