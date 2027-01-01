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
	// DefaultWriteTimeout is how long a connection has to take a response.
	DefaultWriteTimeout = 2 * time.Second
	// DefaultTimeout is how long the handler has for one query.
	DefaultTimeout = 5 * time.Second
)

// Option configures a [Server].
type Option func(*Server) error

// WithRateLimit limits each socket and listener to perSecond queries per second
// with bursts of up to burst. Every message that would get a response counts. A
// UDP message over the limit is dropped. A connection over the limit is not read
// until the limit allows its next query, and is closed if that takes longer than
// the idle timeout. The default is [DefaultRate] and [DefaultBurst].
func WithRateLimit(perSecond float64, burst int) Option {
	return func(s *Server) error {
		if !(perSecond > 0) || math.IsInf(perSecond, 1) || burst < 1 {
			return fmt.Errorf("%w: rate limit %v with burst %d", ErrInvalidOption, perSecond, burst)
		}

		s.rate, s.burst = perSecond, burst

		return nil
	}
}

// WithConcurrency limits how many queries of one socket or listener are handled
// at the same time. A TCP query counts while it is with the handler. A UDP query
// counts until its response is also written and the observer has returned, so
// that neither can pile up queries by stalling. A UDP query over the limit is
// dropped, a TCP query is refused; neither waits. The default is
// [DefaultConcurrency].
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
// for d. It also bounds how long a connection over the rate limit waits. The
// default is [DefaultIdleTimeout].
func WithIdleTimeout(d time.Duration) Option {
	return func(s *Server) error {
		if d <= 0 {
			return fmt.Errorf("%w: idle timeout %v", ErrInvalidOption, d)
		}

		s.idle = d

		return nil
	}
}

// WithWriteTimeout closes a connection that does not take a response within d,
// because its client does not read. The default is [DefaultWriteTimeout].
func WithWriteTimeout(d time.Duration) Option {
	return func(s *Server) error {
		if d <= 0 {
			return fmt.Errorf("%w: write timeout %v", ErrInvalidOption, d)
		}

		s.writeWait = d

		return nil
	}
}

// WithTimeout ends the context of a handler call after d. The server still
// waits for the handler to return, and answers SERVFAIL if that is after d. The
// default is [DefaultTimeout].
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
// and connection deadlines always use the system clock. The clock should not go
// backwards: after a step back the limit does not refill until the clock has
// caught up. The default is [time.Now].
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
// connection it turns away, after the response was written if there is one. A
// query still waiting for the rate limit when serving ends is not reported. f is
// called from several goroutines, including the ones that read, so it must be
// safe for concurrent use and quick. Calls are not rate limited: messages that
// are dropped or over a limit are reported too.
//
// A panic in f is discarded. f must not call [runtime.Goexit] (as
// testing.T.FailNow does): on a goroutine that reads, it ends the serving
// without a return value. By default nothing is observed; a handler that
// panics then leaves no trace but SERVFAIL.
func WithObserver(f func(Event)) Option {
	return func(s *Server) error {
		s.observer = f

		return nil
	}
}
