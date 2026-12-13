package interactive

import (
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/herdr/core"
)

var (
	// ErrInvalid reports a Spec, argument or option this package rejects
	// before it starts or sends anything. It wraps [core.ErrInvalid], so
	// errors.Is matches either.
	ErrInvalid = fmt.Errorf("interactive: invalid argument: %w", core.ErrInvalid)

	// ErrFinished reports that the session's terminal has finished (or,
	// from [Client.Adopt], is not live), so there is nothing to drive.
	ErrFinished = errors.New("interactive: terminal finished")

	// ErrNotReady is what a [*GateError] matches: the session was not in
	// a state the [Gate] allows, so nothing was typed.
	ErrNotReady = errors.New("interactive: session not ready for input")
)

// GateError reports that [Session.Send] typed nothing because the session's
// state did not pass the Gate. errors.Is(err, ErrNotReady) matches it.
type GateError struct {
	// Gate is the gate that refused.
	Gate Gate
	// State is the state that was seen.
	State State
}

// Error implements error.
func (e *GateError) Error() string {
	return fmt.Sprintf("interactive: not ready for input (%s, gate %s)", e.State, e.Gate)
}

// Is reports whether target is ErrNotReady.
func (e *GateError) Is(target error) bool { return target == ErrNotReady }
