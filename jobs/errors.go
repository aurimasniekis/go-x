package jobs

import (
	"errors"

	"github.com/aurimasniekis/go-x/backoff"
)

// Errors returned by this package. Database errors are wrapped with %w, so
// errors.Is and errors.As still reach the driver's error.
var (
	// ErrInvalidOption is returned by NewRunner, Install and Register for a
	// missing database or handler, an empty kind or a value out of range.
	ErrInvalidOption = errors.New("jobs: invalid option")
	// ErrNoHandlers is returned by Run when no kind is registered.
	ErrNoHandlers = errors.New("jobs: no handlers registered")
	// ErrRunning is returned by Register when Run has started, and by Run
	// when it is already running.
	ErrRunning = errors.New("jobs: runner is running")
	// ErrDuplicateKind is returned by Register for a kind that is already
	// registered.
	ErrDuplicateKind = errors.New("jobs: kind already registered")
	// ErrNotFound is returned by Get for an unknown job id.
	ErrNotFound = errors.New("jobs: job not found")
	// ErrPanic wraps the value of a panic recovered from a handler or a
	// Periodic function; the handler's attempt counts as failed.
	ErrPanic = errors.New("jobs: panic")
	// ErrInvalidInterval is returned by Periodic for an interval of zero or
	// less, and for a nil function.
	ErrInvalidInterval = errors.New("jobs: invalid interval")
)

// Permanent marks err as not worth retrying: a handler that returns it
// fails the job at once, whatever attempts are left. The result still
// matches err with errors.Is and errors.As. Permanent(nil) returns nil. It is
// backoff.Permanent, so errors marked by either are treated alike.
func Permanent(err error) error { return backoff.Permanent(err) }

// IsPermanent reports whether err, or an error it wraps, was marked with
// Permanent.
func IsPermanent(err error) bool { return backoff.IsPermanent(err) }
