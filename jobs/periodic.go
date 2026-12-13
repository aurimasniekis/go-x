package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"
)

// PeriodicOption configures Periodic.
type PeriodicOption func(*periodicConfig)

type periodicConfig struct {
	clock       Clock
	log         *slog.Logger
	immediately bool
	onError     func(name string, err error)
	onPanic     func(name string, v any, stack []byte)
}

// PeriodicClock sets the time source of Periodic. The default is the system
// clock. A nil clock is ignored.
func PeriodicClock(c Clock) PeriodicOption {
	return func(cfg *periodicConfig) {
		if c != nil {
			cfg.clock = c
		}
	}
}

// PeriodicLogger sets the logger that receives failures and panics of the
// function. Without it Periodic logs nothing.
func PeriodicLogger(l *slog.Logger) PeriodicOption {
	return func(cfg *periodicConfig) { cfg.log = l }
}

// RunImmediately makes Periodic call the function once at the start, before
// the first wait. By default it waits one interval first.
func RunImmediately() PeriodicOption {
	return func(cfg *periodicConfig) { cfg.immediately = true }
}

// OnError sets a hook called, from Periodic's goroutine, with the name and
// the error each time the function returns one. A panic counts as an error
// and is reported to OnPanic as well.
func OnError(h func(name string, err error)) PeriodicOption {
	return func(cfg *periodicConfig) { cfg.onError = h }
}

// OnPanic sets a hook called, from Periodic's goroutine, with the name, the
// recovered value and the stack each time the function panics.
func OnPanic(h func(name string, v any, stack []byte)) PeriodicOption {
	return func(cfg *periodicConfig) { cfg.onPanic = h }
}

// Periodic calls fn every interval until ctx ends: the right shape for
// recurring housekeeping such as Runner.Purge. The wait starts when a call
// returns, so calls never overlap and a slow call is not followed by a burst
// to catch up. An error or a panic from fn is reported to the hooks and the
// logger and does not stop the loop; the name labels them. fn receives ctx.
//
// It blocks and returns nil once ctx ends, or an error wrapping
// ErrInvalidInterval, without calling fn, when every is zero or less or fn is nil. It is
// safe to run several Periodic loops at once.
func Periodic(ctx context.Context, name string, every time.Duration, fn func(context.Context) error, opts ...PeriodicOption) error {
	if every <= 0 || fn == nil {
		return fmt.Errorf("%w: %s every %v", ErrInvalidInterval, name, every)
	}
	cfg := periodicConfig{clock: systemClock{}}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	log := cfg.log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	log = log.With(slog.String("periodic", name))

	if cfg.immediately && ctx.Err() == nil {
		runOnce(ctx, name, fn, &cfg, log)
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-cfg.clock.After(every):
		}
		// Both channels can be ready at once; do not run fn after cancel.
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		runOnce(ctx, name, fn, &cfg, log)
	}
}

func runOnce(ctx context.Context, name string, fn func(context.Context) error, cfg *periodicConfig, log *slog.Logger) {
	err := func() (err error) {
		defer func() {
			if v := recover(); v != nil {
				stack := debug.Stack()
				err = fmt.Errorf("%w: %v", ErrPanic, v)
				log.Error("jobs: periodic function panicked", slog.Any("panic", v), slog.String("stack", string(stack)))
				if cfg.onPanic != nil {
					callHook(log, "OnPanic", func() { cfg.onPanic(name, v, stack) })
				}
			}
		}()
		return fn(ctx)
	}()
	if err == nil {
		return
	}
	if ctx.Err() == nil {
		log.Warn("jobs: periodic function failed", slog.Any("error", err))
	}
	if cfg.onError != nil {
		callHook(log, "OnError", func() { cfg.onError(name, err) })
	}
}

// callHook runs a user hook and logs a panic from it, so a faulty hook cannot
// stop the loop.
func callHook(log *slog.Logger, hook string, fn func()) {
	defer func() {
		if v := recover(); v != nil {
			log.Error("jobs: periodic hook panicked", slog.String("hook", hook), slog.Any("panic", v), slog.String("stack", string(debug.Stack())))
		}
	}()
	fn()
}
