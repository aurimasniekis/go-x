package backoff

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// DefaultMaxAttempts is how many times [Retry] calls its function, at
// most, unless [WithMaxAttempts] says otherwise.
const DefaultMaxAttempts = 10

// ErrWaitExceedsDeadline is returned, wrapped together with the last error,
// by [Retry] when a delay asked for with [RetryAfter] is longer than the time
// left before the context's deadline, so waiting could only end in a timeout.
var ErrWaitExceedsDeadline = errors.New("backoff: requested wait exceeds the context deadline")

// ErrExhausted is returned, wrapped together with the last error, by
// [Retry] when every allowed attempt failed.
var ErrExhausted = errors.New("backoff: attempts exhausted")

// permanentError marks an error that must not be retried.
type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanent marks err as not worth retrying: [Retry] stops at once and
// returns err itself, without the mark. Retry also stops on an error that
// wraps a Permanent one, and returns that error as it is. The result still
// matches err with errors.Is and errors.As. Permanent(nil) returns nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

// IsPermanent reports whether err, or any error it wraps, was marked with
// [Permanent].
func IsPermanent(err error) bool {
	_, ok := errors.AsType[*permanentError](err)
	return ok
}

// afterError carries a delay the failing side asked for.
type afterError struct {
	err   error
	delay time.Duration
}

func (e *afterError) Error() string { return e.err.Error() }
func (e *afterError) Unwrap() error { return e.err }

// RetryAfter marks err as retryable after exactly delay, such as the
// Retry-After of an HTTP 429 or 503 response. [Retry] waits that long
// instead of the policy's delay, even when it is above [Policy.Max]; a
// negative delay counts as zero. The result still matches err with
// errors.Is and errors.As. RetryAfter(nil, d) returns nil.
//
// The delay is trusted as given, so bound a value parsed from a server
// (such as a Retry-After header) before passing it, or pass
// [WithMaxRequestedDelay] to [Retry]. When the delay is longer than the time
// left before the context's deadline, Retry returns an error wrapping
// [ErrWaitExceedsDeadline] at once instead of waiting.
func RetryAfter(err error, delay time.Duration) error {
	if err == nil {
		return nil
	}
	return &afterError{err: err, delay: max(delay, 0)}
}

// RequestedDelay returns the delay given to [RetryAfter] for err, or for
// the outermost error it wraps that was marked with RetryAfter, and
// whether there was one. Use it where a stored retry schedule replaces
// [Retry].
func RequestedDelay(err error) (time.Duration, bool) {
	if a, ok := errors.AsType[*afterError](err); ok {
		return a.delay, true
	}
	return 0, false
}

// Option configures [Retry].
type Option func(*config)

type config struct {
	maxAttempts int
	maxRequest  time.Duration
	rnd         func() float64
	after       func(time.Duration) <-chan time.Time
	onRetry     func(attempt int, err error, wait time.Duration)
}

// WithMaxAttempts sets how many times [Retry] calls its function, at most,
// including the first call. Zero or less means no limit: Retry then stops
// only on success, a [Permanent] error or the end of the context. The
// default is [DefaultMaxAttempts].
func WithMaxAttempts(n int) Option {
	return func(c *config) { c.maxAttempts = n }
}

// WithMaxRequestedDelay bounds the delays that [RetryAfter] asks for: a
// longer requested delay is clamped to d, so [Retry] waits d instead. Use it
// to keep a server (or a badly parsed Retry-After) from stalling a caller
// for hours. Zero or less means no bound, which is the default. The policy's
// own delays are not affected; they are bounded by [Policy.Max].
func WithMaxRequestedDelay(d time.Duration) Option {
	return func(c *config) { c.maxRequest = d }
}

// WithRand sets the source of jitter passed to [Policy.Delay]. The default
// is nil, which uses math/rand/v2.
func WithRand(rnd func() float64) Option {
	return func(c *config) { c.rnd = rnd }
}

// WithAfter sets the timer [Retry] waits on: after(d) must return a channel
// that receives once d has passed. It has the signature of time.After and
// of the After method of a test clock, so tests can run Retry without
// sleeping. The default is a real timer that is stopped when the context
// ends. A nil after restores the default.
//
// When the context ends during a wait, Retry abandons the channel of a
// custom timer without draining it, so the timer must not block on a send
// (the channel of time.After is buffered).
func WithAfter(after func(time.Duration) <-chan time.Time) Option {
	return func(c *config) { c.after = after }
}

// WithOnRetry sets a function that [Retry] calls after each failed attempt
// it is going to retry, before waiting: attempt is the number of failures
// so far (1 after the first), err is the error the attempt returned and
// wait is the delay about to start. Use it to log or count retries. The
// default does nothing.
func WithOnRetry(fn func(attempt int, err error, wait time.Duration)) Option {
	return func(c *config) { c.onRetry = fn }
}

// Retry calls fn until it returns nil, waiting between calls as p
// [Policy.Delay] says, or as [RetryAfter] asked. It stops and returns:
//
//   - nil, as soon as fn returns nil;
//   - the error itself, without the mark, when fn returns a [Permanent]
//     error (an error that wraps a Permanent one is returned as it is);
//   - an error wrapping [ErrExhausted] and the last error of fn, when the
//     allowed attempts ([WithMaxAttempts]) all failed;
//   - an error wrapping the context's cause (context.Canceled or
//     context.DeadlineExceeded unless a cause was set) and the last error
//     of fn, if any, when ctx ends before a call or during a wait, or a
//     call fails after ctx ended;
//   - an error wrapping [ErrWaitExceedsDeadline] and the last error of fn,
//     when the delay asked for with [RetryAfter] (clamped by
//     [WithMaxRequestedDelay]) is longer than the time left before ctx's
//     deadline; Retry then does not wait at all;
//   - an error wrapping [ErrInvalidPolicy], without calling fn, when
//     [Policy.Validate] rejects p.
//
// fn receives ctx. Retry calls fn from the calling goroutine, one call at
// a time; it is safe to call concurrently when fn and the options'
// functions are. Retry panics if fn is nil.
func Retry(ctx context.Context, p Policy, fn func(context.Context) error, opts ...Option) error {
	if fn == nil {
		panic("backoff: Retry: nil function")
	}
	if err := p.Validate(); err != nil {
		return err
	}
	c := config{maxAttempts: DefaultMaxAttempts}
	for _, opt := range opts {
		opt(&c)
	}

	var last error
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			return stopped(ctx, attempt-1, last)
		}
		last = fn(ctx)
		switch {
		case last == nil:
			return nil
		case IsPermanent(last):
			if perm, ok := last.(*permanentError); ok { //nolint:errorlint // only a top-level mark is removed
				return perm.err
			}
			return last
		case ctx.Err() != nil:
			return stopped(ctx, attempt, last)
		case c.maxAttempts > 0 && attempt >= c.maxAttempts:
			return fmt.Errorf("%w after %d %s: %w", ErrExhausted, attempt, plural(attempt), last)
		}

		wait, ok := RequestedDelay(last)
		if ok {
			if c.maxRequest > 0 {
				wait = min(wait, c.maxRequest)
			}
			if dl, has := ctx.Deadline(); has && wait > 0 && wait > time.Until(dl) {
				return fmt.Errorf("backoff: stopped after %d %s: %w: %w", attempt, plural(attempt), ErrWaitExceedsDeadline, last)
			}
		} else {
			wait = p.Delay(attempt, c.rnd)
		}
		if c.onRetry != nil {
			c.onRetry(attempt, last, wait)
		}
		if !c.wait(ctx, wait) {
			return stopped(ctx, attempt, last)
		}
	}
}

// wait blocks for d or until ctx ends, and reports whether d passed.
func (c *config) wait(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	if c.after != nil {
		select {
		case <-c.after(d):
			return true
		case <-ctx.Done():
			return false
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// stopped is the error Retry returns when ctx ended after attempts calls.
func stopped(ctx context.Context, attempts int, last error) error {
	cause := context.Cause(ctx)
	if last == nil {
		return fmt.Errorf("backoff: stopped before the first attempt: %w", cause)
	}
	return fmt.Errorf("backoff: stopped after %d %s: %w: %w", attempts, plural(attempts), cause, last)
}

// plural returns "attempt" or "attempts" for n.
func plural(n int) string {
	if n == 1 {
		return "attempt"
	}
	return "attempts"
}
