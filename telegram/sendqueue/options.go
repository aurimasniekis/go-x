package sendqueue

import (
	"fmt"
	"log/slog"

	"github.com/aurimasniekis/go-x/clock"
)

// DefaultWorkers is the number of calls that may be in flight together when
// [WithWorkers] is not used.
const DefaultWorkers = 8

// Option configures [New].
type Option func(*config)

type config struct {
	limits    Limits
	workers   int
	clk       clock.Clock
	onBlocked func(chatID int64)
	overflow  func(chatID int64, n int) SendFunc
	observer  func(Event)
	logger    *slog.Logger
	err       error
}

// WithLimits sets the rate limits and queue bounds. The default is
// [DefaultLimits]. [New] returns an error wrapping [ErrInvalidOption] for
// limits that fail [Limits.Validate].
func WithLimits(l Limits) Option { return func(c *config) { c.limits = l } }

// WithWorkers sets how many calls may be in flight together. The default is
// [DefaultWorkers]. A quarter of the workers, rounded down, are kept for
// [Interactive] messages so that a few long multi-call sends waiting in
// [Take] cannot delay a callback answer; with fewer than 4 workers there is
// no reserve. n below 1 makes [New] fail with [ErrInvalidOption].
func WithWorkers(n int) Option {
	return func(c *config) {
		if n < 1 {
			c.err = fmt.Errorf("%w: workers must be at least 1, got %d", ErrInvalidOption, n)

			return
		}

		c.workers = n
	}
}

// WithClock sets the clock that drives the buckets and timers. The default
// is [clock.System]; tests pass a [clock.Fake]. A nil clock is ignored.
func WithClock(clk clock.Clock) Option {
	return func(c *config) {
		if clk != nil {
			c.clk = clk
		}
	}
}

// WithOnBlocked sets a function called once when a chat answers 403 and is
// marked blocked, so the caller can record the block. It is not called by
// [Queue.SetBlocked]. It runs on a queue goroutine, never under the queue's
// lock, and must not block for long.
func WithOnBlocked(f func(chatID int64)) Option { return func(c *config) { c.onBlocked = f } }

// WithOverflow sets how a chat's overflow notice is built when it is sent;
// n is the number of messages dropped since the last notice. The default
// sends "N updates - open the app" as plain text with SendMessage. The
// function is called on the goroutine that makes the call, not under the
// queue's lock, and the SendFunc it returns runs like any other.
func WithOverflow(f func(chatID int64, n int) SendFunc) Option {
	return func(c *config) { c.overflow = f }
}

// WithObserver sets a function that receives an [Event] for every send
// outcome, drop, rate limit and queue wait, for metrics. It runs on a queue
// goroutine or the goroutine of an Enqueue call, never under the queue's lock,
// and must not block for long.
func WithObserver(f func(Event)) Option { return func(c *config) { c.observer = f } }

// WithLogger sets the logger for failed sends. The default is none: the
// queue is silent. Lines carry the priority and Telegram's error, never a
// chat ID or message text.
func WithLogger(l *slog.Logger) Option { return func(c *config) { c.logger = l } }
