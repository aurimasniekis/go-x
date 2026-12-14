package dreamer

import (
	"errors"
	"fmt"
)

// Errors returned by this package. Test for them with errors.Is.
var (
	// ErrDreamOpen means [Dreamer.Run] found an open proposal for the
	// collection and [Plan.Supersede] was not set.
	ErrDreamOpen = errors.New("dreamer: an open proposal is waiting for review")

	// ErrBusy means another dream of the collection finished while
	// [Dreamer.Run] ran (the dream is then discarded, and nothing is
	// stored), or a state change was rejected as stale too many times in a
	// row after reading the state again (the error also wraps
	// [memory.ErrBusy]).
	ErrBusy = errors.New("dreamer: the collection is busy")

	// ErrStale means [Dreamer.Accept] could not merge a proposal because a
	// note it changes was changed since the proposal's base. The store
	// rejected the merge ([memory.ErrConflict]), nothing landed and the
	// proposal is open again: reject it, and the next dream starts from the
	// current notes. [Dreamer.Run] with [Plan.AutoMerge] can return it after
	// the proposal was stored. It is also returned when the base revision is
	// gone and the version a change was made from is unknown or no longer the
	// note's version.
	ErrStale = errors.New("dreamer: the proposal is stale")

	// ErrBudget means the budget ran out. Backends return it, with the
	// output so far, to end a dream early; [Dreamer.Run] keeps that output
	// and sets [Proposal.BudgetExhausted] instead of failing.
	ErrBudget = errors.New("dreamer: budget exhausted")

	// ErrBadReport means a backend's report could not be decoded.
	ErrBadReport = errors.New("dreamer: malformed report")

	// ErrNotFound means a proposal does not exist.
	ErrNotFound = errors.New("dreamer: proposal not found")

	// ErrDecided means a proposal is no longer open, so it cannot be
	// accepted or rejected (or, for Accept, merging).
	ErrDecided = errors.New("dreamer: proposal already decided")

	// ErrInvalidOption means an option, plan or argument value is not
	// valid.
	ErrInvalidOption = errors.New("dreamer: invalid option")
)

// errInternal wraps unexpected internal states.
var errInternal = errors.New("dreamer: internal error")

func errf(sentinel error, format string, args ...any) error {
	return fmt.Errorf("%w: %s", sentinel, fmt.Sprintf(format, args...))
}
