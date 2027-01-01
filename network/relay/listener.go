package relay

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// ListenerOption configures a [Listener].
type ListenerOption func(*Listener) error

// WithAuthorizer checks every stream before it reaches Accept: the token, the
// service and the address the relay says the workload connected to. An error
// (or a panic) refuses the stream before the relay has sent a byte of the
// workload. fn runs concurrently for several streams. Its ctx ends after the
// authorize timeout (see [WithAuthorizeTimeout]), or earlier with the handshake
// timeout, and a stream it allows only after that is refused. fn has to return
// when ctx ends: until it does the stream keeps its place among the pending
// ones, and Serve waits for it. Its error is not logged, since it may quote the
// token.
//
// Without it every stream with a well-formed frame reaches Accept, whatever its
// token, and the caller of Accept has to check [Conn.Token] before the first
// Read or Write.
func WithAuthorizer(fn func(ctx context.Context, token string, s Service, local netip.AddrPort) error) ListenerOption {
	return func(l *Listener) error {
		if fn == nil {
			return fmt.Errorf("%w: nil authorizer", ErrInvalidOption)
		}
		l.authorize = fn
		return nil
	}
}

// WithAuthorizeTimeout bounds the time the authorizer of [WithAuthorizer] has
// for one stream. Every stream it is busy with holds one of the pending places,
// which all relays share, so keep it below half of the relays'
// HandshakeTimeout: a relay then does not give a stream up, and open the next
// one, while the authorizer still works on the first. Default 3 seconds.
func WithAuthorizeTimeout(d time.Duration) ListenerOption {
	return func(l *Listener) error {
		if d <= 0 {
			return fmt.Errorf("%w: authorize timeout %s", ErrInvalidOption, d)
		}
		l.authorizeTimeout = d
		return nil
	}
}

// WithMaxPending bounds the connections that have not reached Accept yet:
// handshaking, being authorized or waiting for Accept. Connections beyond it
// are closed at once. Default 256.
func WithMaxPending(n int) ListenerOption {
	return func(l *Listener) error {
		if n <= 0 {
			return fmt.Errorf("%w: pending limit %d", ErrInvalidOption, n)
		}
		l.maxPending = n
		return nil
	}
}

// WithHandshakeTimeout bounds the time a connection may take to reach Accept.
// Default 10 seconds.
func WithHandshakeTimeout(d time.Duration) ListenerOption {
	return func(l *Listener) error {
		if d <= 0 {
			return fmt.Errorf("%w: handshake timeout %s", ErrInvalidOption, d)
		}
		l.timeout = d
		return nil
	}
}

// WithLogger receives refused and failed connections, at debug level, and
// accept failures as warnings. Default: none. Tokens are never logged.
func WithLogger(log *slog.Logger) ListenerOption {
	return func(l *Listener) error {
		l.log = orDiscard(log)
		return nil
	}
}

// Listener is the gateway side. Streams of one service come from one Accept, so
// TCP goes to the gateway and DNS to the DNS server.
//
// It is safe for concurrent use and must be created with [NewListener].
//
// The limits of a Listener end where a stream reaches Accept. Deadlines and the
// number of accepted streams are up to whoever accepts them.
type Listener struct {
	inner      net.Listener
	tls        *tls.Config
	authorize  func(ctx context.Context, token string, s Service, local netip.AddrPort) error
	maxPending int
	timeout    time.Duration
	// authorizeTimeout bounds one call of authorize.
	authorizeTimeout time.Duration
	log              *slog.Logger

	tcp, dns *serviceListener
	done     chan struct{} // closed when Serve ends
	serving  atomic.Bool
}

// NewListener serves relays on l, with c as the TLS server configuration. It
// takes l over: Serve closes it. When NewListener fails, l is left open. c needs
// a certificate; TLS 1.3 is enforced. It returns an error wrapping [ErrInvalidOption] for a missing argument or a bad option.
// Nothing is accepted before [Listener.Serve].
func NewListener(l net.Listener, c *tls.Config, opts ...ListenerOption) (*Listener, error) {
	if l == nil {
		return nil, fmt.Errorf("%w: nil listener", ErrInvalidOption)
	}
	if c == nil || (len(c.Certificates) == 0 && c.GetCertificate == nil && c.GetConfigForClient == nil) {
		return nil, fmt.Errorf("%w: TLS configuration without a certificate", ErrInvalidOption)
	}
	c = c.Clone()
	c.MinVersion = tls.VersionTLS13
	c.MaxVersion = 0
	out := &Listener{
		inner:      l,
		tls:        c,
		maxPending: defaultMaxPending,
		timeout:    defaultHandshakeTimeout,

		authorizeTimeout: defaultAuthorizeTimeout,
		log:              orDiscard(nil),
		done:             make(chan struct{}),
	}
	for _, o := range opts {
		if err := o(out); err != nil {
			return nil, err
		}
	}
	out.tcp = out.newService()
	out.dns = out.newService()
	return out, nil
}

// Service returns the listener for the streams of s. Its Accept returns *[Conn]
// values and blocks until Serve delivers one; it returns an error wrapping
// net.ErrClosed once the listener is closed or Serve has returned. Closing it
// refuses further streams of s and leaves the others alone.
//
// Every call returns the same listener. For a service other than [TCP] and
// [DNS] the listener is closed from the start. A stream whose service nobody
// accepts is refused after the handshake timeout.
func (l *Listener) Service(s Service) net.Listener {
	switch s {
	case TCP:
		return l.tcp
	case DNS:
		return l.dns
	default:
		sl := l.newService()
		_ = sl.Close()
		return sl
	}
}

// Serve accepts connections until ctx ends or the listener given to
// [NewListener] is closed, and closes that listener. It then cuts what has not
// reached Accept yet; accepted streams stay open and belong to whoever accepted
// them. It returns an error wrapping ctx.Err() or net.ErrClosed, and
// [ErrAlreadyServing] when called a second time.
func (l *Listener) Serve(ctx context.Context) error {
	if !l.serving.CompareAndSwap(false, true) {
		return ErrAlreadyServing
	}
	warn := newSummary(l.log)
	defer warn.close()
	defer close(l.done)
	defer func() { _ = l.inner.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = l.inner.Close() })
	defer stop()

	var wg sync.WaitGroup
	defer wg.Wait()
	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	slots := make(chan struct{}, l.maxPending)
	failures := 0
	for {
		raw, err := l.inner.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("relay: stopped: %w", ctx.Err())
			}
			if errors.Is(err, net.ErrClosed) {
				return fmt.Errorf("relay: accept: %w", err)
			}
			failures++
			warn.warn("relay: accept failed", "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(acceptRetry(failures)):
			}
			continue
		}
		failures = 0
		select {
		case slots <- struct{}{}:
		default:
			l.log.DebugContext(ctx, "relay: too many pending connections", "remote", raw.RemoteAddr())
			_ = raw.Close()
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := l.admit(connCtx, raw); err != nil {
				l.log.DebugContext(ctx, "relay: connection refused", "remote", raw.RemoteAddr(), "error", err)
			}
		})
	}
}

var (
	errNotAuthorized  = errors.New("relay: not authorized")
	errUnknownService = errors.New("relay: unknown service")
)

// admit takes one connection from the handshake to Accept. Unless it gets
// there, it is closed.
func (l *Listener) admit(ctx context.Context, raw net.Conn) (err error) {
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()

	conn := raw
	delivered := false
	// Deferred, so that an authorizer that ends the goroutine closes it too.
	defer func() {
		if !delivered {
			_ = conn.Close()
		}
	}()

	watched := &watchedConn{Conn: raw}
	tc := tls.Server(watched, l.tls)
	if err := tc.HandshakeContext(ctx); err != nil {
		return fmt.Errorf("relay: TLS handshake: %w", err)
	}
	// GetConfigForClient can replace the configuration, and with it the floor.
	if v := tc.ConnectionState().Version; v < tls.VersionTLS13 {
		return fmt.Errorf("%w: %#04x", errVersion, v)
	}
	f, err := readFrame(tc)
	if err != nil {
		return err
	}
	token := f.token
	s := &session{Conn: tc, raw: watched, service: f.service, local: f.local, token: func() string { return token }}
	// From here on, closing says that the stream is refused.
	conn = s

	var to *serviceListener
	switch f.service {
	case TCP:
		to = l.tcp
	case DNS:
		to = l.dns
	default:
		return errUnknownService
	}
	if err := l.check(ctx, f); err != nil {
		return err
	}
	// Past this point the timeout closes nothing by itself: a delivered
	// connection must not be cut behind its owner's back.
	if !stop() {
		return fmt.Errorf("relay: handshake: %w", ctx.Err())
	}
	select {
	case <-to.closed:
		return fmt.Errorf("relay: %s: %w", f.service, net.ErrClosed)
	default:
	}
	select {
	case to.conns <- &Conn{Conn: s}:
		delivered = true
		return nil
	case <-to.closed:
		return fmt.Errorf("relay: %s: %w", f.service, net.ErrClosed)
	case <-ctx.Done():
		return fmt.Errorf("relay: %s not accepted: %w", f.service, ctx.Err())
	}
}

func (l *Listener) check(ctx context.Context, f frame) (err error) {
	if l.authorize == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("%w: the authorizer panicked", errNotAuthorized)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, l.authorizeTimeout)
	defer cancel()
	if l.authorize(ctx, f.token, f.service, f.local) != nil {
		return errNotAuthorized
	}
	if ctx.Err() != nil {
		return fmt.Errorf("%w: %w", errNotAuthorized, ctx.Err())
	}
	return nil
}

type serviceListener struct {
	parent *Listener
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *Listener) newService() *serviceListener {
	return &serviceListener{parent: l, conns: make(chan net.Conn), closed: make(chan struct{})}
}

// Accept returns the next stream of the service.
func (s *serviceListener) Accept() (net.Conn, error) {
	select {
	case <-s.closed:
	case <-s.parent.done:
	default:
		select {
		case c := <-s.conns:
			return c, nil
		case <-s.closed:
		case <-s.parent.done:
		}
	}
	return nil, fmt.Errorf("relay: accept: %w", net.ErrClosed)
}

// Close stops Accept. It does not stop Serve.
func (s *serviceListener) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

// Addr returns the address of the listener given to NewListener.
func (s *serviceListener) Addr() net.Addr { return s.parent.inner.Addr() }
