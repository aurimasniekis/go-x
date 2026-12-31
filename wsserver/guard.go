package wsserver

import (
	"context"
	"errors"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/httpserver"
)

const (
	defaultCheckEvery = time.Minute
	checkTimeout      = 10 * time.Second
)

// Guard ends a connection when the sign-in behind it ends. The zero Guard is
// refused: set Check, or use ContextGuard. Signal and Every only say when to
// run Check, so a Guard that sets one of them without Check is refused too,
// also one from ContextGuard. A request context canceled with
// httpserver.ErrDraining is a drain (ErrDraining), not a sign-out.
type Guard struct {
	// Check returns nil while the sign-in is good. An error wrapping
	// ErrSessionEnded or session.ErrUnauthorized ends the connection as
	// "session ended"; any other error, and a check that takes longer than
	// 10 seconds, ends it as "check failed". Check must not record a use of
	// the session (Manager.Validate, not Authenticate). Calls for one
	// connection never overlap. Check must return when its context ends:
	// until it does, the connection keeps its place in the limits.
	//
	// A panic in the first check, inside Accept, continues up the handler's
	// goroutine. A panic in a later one ends the connection as "check
	// failed" and is logged at Error with its stack and the type of the
	// panic value, never the value.
	Check func(ctx context.Context) error
	// Signal asks for a check now, such as session.StreamWatch.C. A closed
	// channel is ignored. Nil disables it.
	Signal <-chan struct{}
	// Every is the time between checks. Zero means one minute. It cannot be
	// turned off; a negative value is refused.
	Every time.Duration

	// context makes the request's context part of the guard.
	context bool
}

// ContextGuard says that the request's context is the guard: the connection
// ends as "session ended" when the context is canceled with a cause other
// than context.Canceled or context.DeadlineExceeded. Use it behind
// middleware that cancels the context at sign-out, such as
// webapi.API.EndWithSession: without middleware that cancels the context at
// sign-out, nothing ends the socket when the session does. Set Check on the
// result to add a check of your own, for example of a permission.
func ContextGuard() Guard { return Guard{context: true} }

func (g Guard) valid() bool {
	if g.Check == nil {
		return g.context && g.Signal == nil && g.Every == 0
	}
	return g.Every >= 0
}

func (g Guard) every() time.Duration {
	if g.Every == 0 {
		return defaultCheckEvery
	}
	return g.Every
}

// signedOut reports whether the end of the request context means the sign-in
// ended.
func (g Guard) signedOut(cause error) bool {
	return g.context && cause != nil && !errors.Is(cause, httpserver.ErrDraining) &&
		!errors.Is(cause, context.Canceled) && !errors.Is(cause, context.DeadlineExceeded)
}

// classify turns the error of a check into the cause of an end.
func classify(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrSessionEnded), errors.Is(err, session.ErrUnauthorized):
		return ErrSessionEnded
	default:
		return ErrGuardFailed
	}
}
