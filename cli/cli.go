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
	// report a process ended by SIGINT.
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
// default is [os.Interrupt] and [syscall.SIGTERM]; no signals disables it.
// [Execute] ignores it.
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

// Main runs run with os.Args[1:], os.Stdout and os.Stderr and a context
// canceled by SIGINT or SIGTERM, then exits the process with the
// [ExitCode] of its error. It does not return.
func Main(run Func, opts ...Option) {
	c := newConfig(opts)
	ctx, stop := signal.NotifyContext(context.Background(), c.signals...)
	code := Execute(ctx, run, os.Args[1:], os.Stdout, os.Stderr, opts...)
	stop()
	os.Exit(code) //nolint:revive // Main is the process exit point by design
}

// Execute runs run and returns the exit code, printing the error to stderr
// unless it is an [ExitError] without a cause. A nil run is a programmer
// error and panics.
func Execute(ctx context.Context, run Func, args []string, stdout, stderr io.Writer, opts ...Option) int {
	c := newConfig(opts)
	err := run(ctx, args, stdout, stderr)
	if err == nil {
		return 0
	}
	if ee, ok := errors.AsType[*ExitError](err); !ok || ee.Err != nil {
		if c.name != "" {
			_, _ = fmt.Fprintf(stderr, "%s: %v\n", c.name, err)
		} else {
			_, _ = fmt.Fprintf(stderr, "%v\n", err)
		}
	}
	return ExitCode(err)
}
