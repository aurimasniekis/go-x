package dns

import (
	"fmt"
	"math"
	"time"
)

// Defaults of the options of [NewServer].
const (
	// DefaultRate is the sustained number of queries per second of one socket
	// or listener.
	DefaultRate = 500
	// DefaultBurst is the number of queries that may arrive at once.
	DefaultBurst = 1000
	// DefaultConcurrency is the number of queries one socket or listener
	// handles at the same time.
	DefaultConcurrency = 128
	// DefaultMaxConns is the number of open connections of one listener.
	DefaultMaxConns = 128
	// DefaultIdleTimeout is how long a connection may go without a query.
	DefaultIdleTimeout = 30 * time.Second
	// DefaultTimeout is how long the handler has for one query.
	DefaultTimeout = 5 * time.Second
)

// Option configures a [Server].
type Option func(*Server) error

// WithRateLimit limits each socket and listener to perSecond queries per second
// with bursts of up to burst. Every message that would get a response counts. A
// UDP message over the limit is dropped, a TCP query is refused. The default is
// [DefaultRate] and [DefaultBurst].
func WithRateLimit(perSecond float64, burst int) Option {
	return func(s *Server) error {
		if !(perSecond > 0) || math.IsInf(perSecond, 1) || burst < 1 {
			return fmt.Errorf("%w: rate limit %v with burst %d", ErrInvalidOption, perSecond, burst)
		}

		s.rate, s.burst = perSecond, burst

		return nil
	}
}

// WithConcurrency limits how many queries of one socket or listener are with the
// handler at the same time. A UDP query over the limit is dropped, a TCP query
// is refused; neither waits. The default is [DefaultConcurrency].
func WithConcurrency(n int) Option {
	return func(s *Server) error {
		if n < 1 {
			return fmt.Errorf("%w: concurrency %d", ErrInvalidOption, n)
		}

		s.concurrency = n

		return nil
	}
}

// WithMaxConns limits the open connections of one listener. Further connections
// are closed at once. The default is [DefaultMaxConns].
func WithMaxConns(n int) Option {
	return func(s *Server) error {
		if n < 1 {
			return fmt.Errorf("%w: max connections %d", ErrInvalidOption, n)
		}

		s.maxConns = n

		return nil
	}
}

// WithIdleTimeout closes a connection that has not delivered a complete query
// for d, and one that does not take a response within d. The default is
// [DefaultIdleTimeout].
func WithIdleTimeout(d time.Duration) Option {
	return func(s *Server) error {
		if d <= 0 {
			return fmt.Errorf("%w: idle timeout %v", ErrInvalidOption, d)
		}

		s.idle = d

		return nil
	}
}

// WithTimeout ends the context of a handler call after d. The server still
// waits for the handler to return. The default is [DefaultTimeout].
func WithTimeout(d time.Duration) Option {
	return func(s *Server) error {
		if d <= 0 {
			return fmt.Errorf("%w: timeout %v", ErrInvalidOption, d)
		}

		s.timeout = d

		return nil
	}
}

// WithClock sets the source of the current time for the rate limit. Timeouts
// and connection deadlines always use the system clock. The default is
// [time.Now].
func WithClock(now func() time.Time) Option {
	return func(s *Server) error {
		if now == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}

		s.now = now

		return nil
	}
}

// WithObserver calls f once for every message the server reads and for every
// connection it turns away, after the response was written if there is one. f
// is called from several goroutines, including the ones that read, so it must
// be safe for concurrent use and quick. A panic in f is discarded. By default
// nothing is observed.
func WithObserver(f func(Event)) Option {
	return func(s *Server) error {
		s.observer = f

		return nil
	}
}
