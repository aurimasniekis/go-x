package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// Exit codes used by [ExitCode].
const (
	// ExitFailure is the code for any error without a more specific code.
	ExitFailure = 1
	// ExitUsage is the code for an error that wraps [ErrUsage].
	ExitUsage = 2
	// ExitInterrupted is the code for a canceled context, as shells
	// report a process ended by SIGINT. [Main] exits with 128 plus the
	// signal number instead when a signal caused the cancellation.
	ExitInterrupted = 130
)

// ErrUsage marks an error as a command-line usage mistake: unknown
// command, bad flag, missing argument. Wrap it with %w; [ExitCode] maps it
// to [ExitUsage].
var ErrUsage = errors.New("usage error")

// Func is the body of a program or of one command. It receives the
// arguments without the program name, and writers for the standard
// streams. It returns nil on success.
type Func func(ctx context.Context, args []string, stdout, stderr io.Writer) error

// ExitError carries an explicit exit code. When Err is nil nothing is
// printed, so a command that already reported its problem can exit
// non-zero quietly. An ExitError is safe for concurrent use.
type ExitError struct {
	// Code is the process exit code. Zero or negative means [ExitFailure].
	Code int
	// Err is the cause; may be nil.
	Err error
}

// Error implements error.
func (e *ExitError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("exit status %d", e.code())
	}
	return e.Err.Error()
}

// Unwrap returns the cause.
func (e *ExitError) Unwrap() error { return e.Err }

func (e *ExitError) code() int {
	if e.Code <= 0 {
		return ExitFailure
	}
	return e.Code
}

// ExitCode maps err to a process exit code: 0 for nil, the code of the
// first [ExitError] in the chain, [ExitUsage] for [ErrUsage],
// [ExitInterrupted] for [context.Canceled] and [ExitFailure] otherwise.
// [Main] refines the canceled case to 128 plus the number of the signal
// it received.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := errors.AsType[*ExitError](err); ok {
		return ee.code()
	}
	switch {
	case errors.Is(err, ErrUsage):
		return ExitUsage
	case errors.Is(err, context.Canceled):
		return ExitInterrupted
	}
	return ExitFailure
}

type config struct {
	name    string
	signals []os.Signal
}

// Option configures [Main] and [Execute].
type Option func(*config)

// WithName sets the program name that prefixes error messages
// ("name: message"). The default is no prefix.
func WithName(name string) Option { return func(c *config) { c.name = name } }

// WithSignals sets the signals that cancel the context in [Main]. The
// default is [os.Interrupt] and [syscall.SIGTERM]; calling it with no
// signals disables signal handling, so the context is never canceled by
// one. [Execute] ignores it.
func WithSignals(sig ...os.Signal) Option {
	return func(c *config) { c.signals = append([]os.Signal{}, sig...) }
}

func newConfig(opts []Option) config {
	c := config{signals: []os.Signal{os.Interrupt, syscall.SIGTERM}}
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	return c
}

// signalError is the cancellation cause recorded when a signal arrives.
type signalError struct{ sig os.Signal }

func (e *signalError) Error() string { return e.sig.String() + " signal received" }

// notify returns a context canceled by the first of signals, with that
// signal as its cause, and a stop function. After the first signal it
// restores the default signal behavior, so a second signal ends the
// process even while shutdown hangs. With no signals the context is never
// canceled by one and the signals keep their default behavior.
func notify(parent context.Context, signals []os.Signal) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	if len(signals) == 0 {
		return ctx, func() { cancel(context.Canceled) }
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, signals...)
	done := make(chan struct{})
	go func() {
		select {
		case sig := <-ch:
			signal.Stop(ch) // before cancel: a second signal must already be default
			cancel(&signalError{sig: sig})
		case <-done:
		}
	}()
	return ctx, func() {
		signal.Stop(ch)
		close(done)
		cancel(context.Canceled)
	}
}

// Main runs run with os.Args[1:], os.Stdout and os.Stderr and a context
// canceled by the first SIGINT or SIGTERM (see [WithSignals]), then exits
// the process with the [ExitCode] of its error. It does not return.
//
// After the first signal the default signal behavior is restored, so a
// second one terminates the process immediately. When a signal canceled
// the context and run returned a [context.Canceled] error, Main prints
// nothing and exits with 128 plus the signal number (130 for SIGINT, 143
// for SIGTERM).
func Main(run Func, opts ...Option) {
	code := runMain(run, os.Args[1:], os.Stdout, os.Stderr, opts)
	os.Exit(code) //nolint:revive // Main is the process exit point by design
}

func runMain(run Func, args []string, stdout, stderr io.Writer, opts []Option) int {
	c := newConfig(opts)
	ctx, stop := notify(context.Background(), c.signals)
	defer stop()
	return execute(ctx, run, args, stdout, stderr, c, func(err error) int {
		var se *signalError
		if errors.As(context.Cause(ctx), &se) && ExitCode(err) == ExitInterrupted {
			if n, ok := se.sig.(syscall.Signal); ok {
				return 128 + int(n)
			}
		}
		return ExitCode(err)
	})
}

// Execute runs run and returns the exit code, printing the error to stderr
// unless it is a bare [ExitError] without a cause, a usage error already
// reported by flag parsing, or a [context.Canceled] error returned after
// ctx was canceled. A nil run is a programmer error and panics.
func Execute(ctx context.Context, run Func, args []string, stdout, stderr io.Writer, opts ...Option) int {
	return execute(ctx, run, args, stdout, stderr, newConfig(opts), ExitCode)
}

func execute(ctx context.Context, run Func, args []string, stdout, stderr io.Writer, c config, code func(error) int) int {
	err := run(ctx, args, stdout, stderr)
	if err == nil {
		return 0
	}
	if !quiet(ctx, err) {
		if c.name != "" {
			_, _ = fmt.Fprintf(stderr, "%s: %v\n", c.name, err)
		} else {
			_, _ = fmt.Fprintf(stderr, "%v\n", err)
		}
	}
	return code(err)
}

// reported marks a usage error whose message was already printed.
type reported struct{}

func (reported) Error() string { return ErrUsage.Error() }

// Is reports whether target is [ErrUsage].
func (reported) Is(target error) bool { return target == ErrUsage }

func quiet(ctx context.Context, err error) bool {
	if errors.As(err, new(reported)) {
		return true
	}
	if ee, ok := err.(*ExitError); ok { //nolint:errorlint // only a bare ExitError is silent
		return ee.Err == nil
	}
	if _, ok := errors.AsType[*ExitError](err); ok {
		return false
	}
	return errors.Is(err, context.Canceled) && ctx.Err() != nil
}
