package relay

import (
	"errors"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
)

// Service is what a forwarded stream carries.
type Service uint8

const (
	// TCP is a connection the workload opened.
	TCP Service = 1
	// DNS is a stream of DNS messages with two-byte lengths, as in DNS over
	// TCP.
	DNS Service = 2
)

// String returns "tcp", "dns" or "unknown".
func (s Service) String() string {
	switch s {
	case TCP:
		return "tcp"
	case DNS:
		return "dns"
	default:
		return "unknown"
	}
}

var (
	// ErrInvalidConfig is returned by [Run] for a configuration it refuses.
	ErrInvalidConfig = errors.New("relay: invalid configuration")

	// ErrInterfaceLost is returned by [Run] when the interface that holds the
	// listen address is gone or was recreated. Starting Run again serves the new
	// one.
	ErrInterfaceLost = errors.New("relay: the interface of the listen address was lost")

	// ErrInvalidOption is returned by [NewListener] for a bad argument or
	// option.
	ErrInvalidOption = errors.New("relay: invalid option")

	// errVersion marks a peer that negotiated an old TLS version.
	errVersion = errors.New("relay: TLS version is too old")

	// ErrAlreadyServing is returned by [Listener.Serve] when it was called
	// before.
	ErrAlreadyServing = errors.New("relay: already serving")
)

const (
	dnsPort = 53

	defaultHandshakeTimeout = 10 * time.Second
	defaultIdleTimeout      = time.Hour
	defaultMaxStreams       = 1024
	defaultMaxOpening       = 32
	defaultDNSStreamAge     = 5 * time.Minute
	defaultMaxPending       = 256
	defaultAuthorizeTimeout = 3 * time.Second
)

// Timers use the time package, not clock.Clock: what is timed here are network
// deadlines, which need real time, and testing/synctest covers them in tests.

// acceptRetry paces an accept loop after an error that did not close the
// listener, such as running out of file descriptors.
func acceptRetry(failures int) time.Duration {
	return backoff.Policy{Base: 5 * time.Millisecond, Max: time.Second}.Delay(failures, nil)
}

func orDiscard(l *slog.Logger) *slog.Logger {
	if l == nil {
		return slog.New(slog.DiscardHandler)
	}
	return l
}
