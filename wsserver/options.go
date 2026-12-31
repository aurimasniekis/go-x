package wsserver

import (
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-x/clock"
)

const (
	defaultMaxConns        = 1000
	defaultMaxConnsPerUser = 20

	defaultReadLimit    = 32 << 10
	defaultPingEvery    = 30 * time.Second
	defaultPingTimeout  = 10 * time.Second
	defaultWriteTimeout = 30 * time.Second
	defaultCloseTimeout = 5 * time.Second
	defaultSendBuffer   = 64 << 10
)

type serverConfig struct {
	logger        *slog.Logger
	clock         clock.Clock
	maxConns      int
	maxPerUser    int
	loopbackAlias bool
	connDefaults  []ConnOption
	errorWriter   func(w http.ResponseWriter, r *http.Request, err error)
}

// ServerOption configures New.
type ServerOption func(*serverConfig) error

// WithLogger sets the logger. Default: silent.
func WithLogger(l *slog.Logger) ServerOption {
	return func(c *serverConfig) error {
		if l == nil {
			return fmt.Errorf("%w: nil logger", ErrInvalidOption)
		}
		c.logger = l
		return nil
	}
}

// WithClock sets the clock of the connections' timers. Default
// clock.System(). The WebSocket library's own limits stay on the wall clock.
func WithClock(clk clock.Clock) ServerOption {
	return func(c *serverConfig) error {
		if clk == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}
		c.clock = clk
		return nil
	}
}

// WithMaxConns limits the open connections of the Server. Default 1000;
// 0 means no limit.
func WithMaxConns(n int) ServerOption {
	return func(c *serverConfig) error {
		if n < 0 {
			return fmt.Errorf("%w: negative connection limit", ErrInvalidOption)
		}
		c.maxConns = n
		return nil
	}
}

// WithMaxConnsPerUser limits the open connections of one Subject.UserID.
// Default 20; 0 means no limit.
func WithMaxConnsPerUser(n int) ServerOption {
	return func(c *serverConfig) error {
		if n < 0 {
			return fmt.Errorf("%w: negative connection limit", ErrInvalidOption)
		}
		c.maxPerUser = n
		return nil
	}
}

// WithLoopbackAlias treats loopback host names as equal in the origin check,
// for development only; see session.SameOrigin.
func WithLoopbackAlias() ServerOption {
	return func(c *serverConfig) error {
		c.loopbackAlias = true
		return nil
	}
}

// WithConnDefaults sets options for every connection, applied before
// Accept's own.
func WithConnDefaults(opts ...ConnOption) ServerOption {
	return func(c *serverConfig) error {
		c.connDefaults = append(c.connDefaults, opts...)
		return nil
	}
}

// WithErrorWriter replaces the refusal response. Default: problem+json
// through apperr.WriteProblem. err has an *apperr.Error in its chain.
func WithErrorWriter(f func(w http.ResponseWriter, r *http.Request, err error)) ServerOption {
	return func(c *serverConfig) error {
		if f == nil {
			return fmt.Errorf("%w: nil error writer", ErrInvalidOption)
		}
		c.errorWriter = f
		return nil
	}
}

type connConfig struct {
	readLimit    int64
	pingEvery    time.Duration
	pingTimeout  time.Duration
	writeTimeout time.Duration
	closeTimeout time.Duration
	control      bounds
	bulk         bounds
	sendBuffer   int
	closeStatus  func(cause error) (StatusCode, string, bool)
}

func newConnConfig(opts ...[]ConnOption) (connConfig, error) {
	c := connConfig{
		readLimit:    defaultReadLimit,
		pingEvery:    defaultPingEvery,
		pingTimeout:  defaultPingTimeout,
		writeTimeout: defaultWriteTimeout,
		closeTimeout: defaultCloseTimeout,
		control:      bounds{messages: 256, bytes: 256 << 10},
		bulk:         bounds{messages: 1024, bytes: 1 << 20},
		sendBuffer:   defaultSendBuffer,
	}
	for _, list := range opts {
		for _, o := range list {
			if o == nil {
				return c, fmt.Errorf("%w: nil option", ErrInvalidOption)
			}
			if err := o(&c); err != nil {
				return c, err
			}
		}
	}
	return c, nil
}

// ConnOption configures one connection.
type ConnOption func(*connConfig) error

// WithReadLimit sets the largest message the peer may send. Default 32 KiB.
func WithReadLimit(bytes int64) ConnOption {
	return func(c *connConfig) error {
		if bytes <= 0 {
			return fmt.Errorf("%w: read limit must be positive", ErrInvalidOption)
		}
		c.readLimit = bytes
		return nil
	}
}

// WithPing sets the time between pings and how long to wait for the pong.
// Default 30 seconds and 10 seconds. Pings cannot be turned off.
func WithPing(every, timeout time.Duration) ConnOption {
	return func(c *connConfig) error {
		if every <= 0 || timeout <= 0 {
			return fmt.Errorf("%w: ping times must be positive", ErrInvalidOption)
		}
		c.pingEvery, c.pingTimeout = every, timeout
		return nil
	}
}

// WithWriteTimeout sets how long one message may take to be written. A
// blocked write ends the connection after between one and two timeouts.
// Default 30 seconds.
//
// The time includes sending what is already in the socket's send buffer, so
// the size of that buffer (WithSendBuffer) divided by the speed of the
// slowest link you serve must stay well below both this timeout and the ping
// timeout. Otherwise a peer that reads steadily but slowly is cut.
//
// A ping sent by the peer during a write that lasts more than 5 seconds ends
// the connection too: that is a limit of the WebSocket library. Browser pages
// cannot send pings.
func WithWriteTimeout(d time.Duration) ConnOption {
	return func(c *connConfig) error {
		if d <= 0 {
			return fmt.Errorf("%w: write timeout must be positive", ErrInvalidOption)
		}
		c.writeTimeout = d
		return nil
	}
}

// WithCloseTimeout sets how long the end of a connection may take: flushing
// the queue and the close handshake. After it the connection is cut. Default
// 5 seconds.
func WithCloseTimeout(d time.Duration) ConnOption {
	return func(c *connConfig) error {
		if d <= 0 {
			return fmt.Errorf("%w: close timeout must be positive", ErrInvalidOption)
		}
		c.closeTimeout = d
		return nil
	}
}

// WithControlQueue bounds the queue of Control messages. Default 256
// messages and 256 KiB.
func WithControlQueue(messages, bytes int) ConnOption {
	return func(c *connConfig) error {
		if messages <= 0 || bytes <= 0 {
			return fmt.Errorf("%w: queue bounds must be positive", ErrInvalidOption)
		}
		c.control = bounds{messages: messages, bytes: bytes}
		return nil
	}
}

// WithBulkQueue bounds the queue of Bulk messages. Default 1024 messages and
// 1 MiB.
func WithBulkQueue(messages, bytes int) ConnOption {
	return func(c *connConfig) error {
		if messages <= 0 || bytes <= 0 {
			return fmt.Errorf("%w: queue bounds must be positive", ErrInvalidOption)
		}
		c.bulk = bounds{messages: messages, bytes: bytes}
		return nil
	}
}

// WithSendBuffer sets the socket's send buffer. A small one lets Control
// messages overtake more of the bulk data, at the cost of throughput over
// long round trips. Default 64 KiB; 0 keeps the system's default. The system
// may allocate more than asked for.
//
// The buffer's size divided by the speed of the slowest link must stay well
// below both the write timeout and the ping timeout (WithWriteTimeout,
// WithPing).
func WithSendBuffer(bytes int) ConnOption {
	return func(c *connConfig) error {
		if bytes < 0 {
			return fmt.Errorf("%w: negative send buffer", ErrInvalidOption)
		}
		c.sendBuffer = bytes
		return nil
	}
}

// WithCloseStatus chooses the close code and reason for connections the
// module ends: the handler returned, ErrDraining, ErrSessionEnded or
// ErrGuardFailed. ok false keeps the default. cause is what Conn.Err will
// return. A code Conn.Close would refuse keeps the default and logs a
// warning. f must be safe for concurrent use and should return quickly. It
// runs on the module's goroutines and must not call Conn.Close, which would
// wait for them. A panic in it is recovered: the default is used and the
// panic is logged at Error with its stack and the type of its value.
func WithCloseStatus(f func(cause error) (code StatusCode, reason string, ok bool)) ConnOption {
	return func(c *connConfig) error {
		if f == nil {
			return fmt.Errorf("%w: nil close status func", ErrInvalidOption)
		}
		c.closeStatus = f
		return nil
	}
}
