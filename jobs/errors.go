package jobs

import (
	"errors"

	"github.com/aurimasniekis/go-x/backoff"
)

// Errors returned by this package. Database errors are wrapped with %w, so
// errors.Is and errors.As still reach the driver's error.
var (
	// ErrInvalidOption is returned by NewRunner, Install and Register for a
	// missing database or handler, an empty kind or a value out of range, and
	// by NewScheduler for an empty or duplicate task name.
	ErrInvalidOption = errors.New("jobs: invalid option")
	// ErrNoHandlers is returned by Run when no kind is registered.
	ErrNoHandlers = errors.New("jobs: no handlers registered")
	// ErrRunning is returned by Runner.Register when Run has started, by
	// Runner.Run and Scheduler.Run when already running, and by
	// Scheduler.Start for a task whose run is in progress.
	ErrRunning = errors.New("jobs: already running")
	// ErrNotRunning is returned by Scheduler.Start while Run is not active or
	// is shutting down.
	ErrNotRunning = errors.New("jobs: scheduler is not running")
	// ErrDuplicateKind is returned by Register for a kind that is already
	// registered.
	ErrDuplicateKind = errors.New("jobs: kind already registered")
	// ErrNotFound is returned by Get for an unknown job id, and by
	// Scheduler.Start for an unknown task name.
	ErrNotFound = errors.New("jobs: job not found")
	// ErrPanic wraps the value of a panic recovered from a handler, a
	// Periodic function or a Scheduler task; the attempt or run counts as
	// failed.
	ErrPanic = errors.New("jobs: panic")
	// ErrInvalidInterval is returned by Periodic and NewScheduler for an
	// interval of zero or less, and for a nil function.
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
