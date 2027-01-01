package relay

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"
)

// ClientConfig configures the trusted process next to a workload.
//
// Listen, Gateway, TLS and Token are required, as is at least one of Ports and
// DNS. The other fields have defaults.
type ClientConfig struct {
	Listen  netip.Addr  // the address on the workload's network, never unspecified
	Ports   []uint16    // TCP ports to accept, such as 80 and 443
	DNS     bool        // also accept UDP and TCP port 53
	Gateway string      // host:port of the gateway's relay listener
	TLS     *tls.Config // verifies the gateway; TLS 1.3 is enforced

	// Token returns the token for one new stream. It is called for every
	// stream, so it can hand out renewed tokens, and should return when ctx
	// ends. It must be safe for concurrent use.
	Token func(ctx context.Context) (string, error)

	// HandshakeTimeout bounds the time from accepting a workload connection to
	// the gateway's acceptance of its stream: token, dial, TLS and reply. It is
	// also how long an unanswered DNS query is remembered. Default 10 seconds.
	HandshakeTimeout time.Duration

	// IdleTimeout closes a TCP stream that has moved no byte in either
	// direction for this long, also one whose peer stopped reading. Default one
	// hour; negative means never.
	IdleTimeout time.Duration

	// MaxStreams bounds the TCP streams that are open or being opened at once.
	// Connections beyond it are closed at once. Default 1024.
	MaxStreams int

	// Logger receives failures. Default: none. Tokens are never logged, and
	// neither is the error a failing Token returns.
	Logger *slog.Logger

	// Dial connects to Gateway and is used for nothing else. Default: a
	// net.Dialer.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)

	// ListenStream opens the TCP listeners. Default: net.ListenConfig.Listen.
	ListenStream func(ctx context.Context, network, address string) (net.Listener, error)

	// ListenPacket opens the UDP socket for DNS. Default:
	// net.ListenConfig.ListenPacket.
	ListenPacket func(ctx context.Context, network, address string) (net.PacketConn, error)
}

// withDefaults validates c and returns a copy that is complete and shares no
// memory the caller can change.
func (c ClientConfig) withDefaults() (ClientConfig, error) {
	invalid := func(format string, a ...any) (ClientConfig, error) {
		return ClientConfig{}, fmt.Errorf("%w: %s", ErrInvalidConfig, fmt.Sprintf(format, a...))
	}
	c.Listen = c.Listen.Unmap()
	switch {
	case !c.Listen.IsValid():
		return invalid("no listen address")
	case c.Listen.IsUnspecified():
		return invalid("listen address %s is unspecified", c.Listen)
	case c.Listen.IsMulticast():
		return invalid("listen address %s is multicast", c.Listen)
	case len(c.Ports) == 0 && !c.DNS:
		return invalid("neither ports nor DNS")
	}
	c.Ports = slices.Clone(c.Ports)
	slices.Sort(c.Ports)
	for i, p := range c.Ports {
		switch {
		case p == 0:
			return invalid("port 0")
		case i > 0 && c.Ports[i-1] == p:
			return invalid("port %d twice", p)
		case p == dnsPort && c.DNS:
			return invalid("port 53 belongs to DNS")
		}
	}
	host, port, err := net.SplitHostPort(c.Gateway)
	if err != nil {
		return ClientConfig{}, fmt.Errorf("%w: gateway: %w", ErrInvalidConfig, err)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 || host == "" {
		return invalid("gateway %q needs a host and a port number", c.Gateway)
	}
	if ip, err := netip.ParseAddr(host); err == nil && ip.Unmap().IsUnspecified() {
		return invalid("gateway %q is unspecified", c.Gateway)
	}
	switch {
	case c.TLS == nil:
		return invalid("no TLS configuration")
	case c.TLS.InsecureSkipVerify:
		return invalid("InsecureSkipVerify: the gateway must be verified")
	case c.Token == nil:
		return invalid("no token source")
	case c.HandshakeTimeout < 0:
		return invalid("negative handshake timeout")
	case c.MaxStreams < 0:
		return invalid("negative stream limit")
	}
	c.TLS = c.TLS.Clone()
	c.TLS.MinVersion = tls.VersionTLS13
	c.TLS.MaxVersion = 0
	if c.TLS.ServerName == "" {
		c.TLS.ServerName = host
	}
	if c.HandshakeTimeout == 0 {
		c.HandshakeTimeout = defaultHandshakeTimeout
	}
	if c.IdleTimeout == 0 {
		c.IdleTimeout = defaultIdleTimeout
	}
	if c.MaxStreams == 0 {
		c.MaxStreams = defaultMaxStreams
	}
	c.Logger = orDiscard(c.Logger)
	if c.Dial == nil {
		c.Dial = (&net.Dialer{}).DialContext
	}
	if c.ListenStream == nil {
		c.ListenStream = (&net.ListenConfig{}).Listen
	}
	if c.ListenPacket == nil {
		c.ListenPacket = (&net.ListenConfig{}).ListenPacket
	}
	return c, nil
}

type client struct {
	ClientConfig

	slots chan struct{}
}

// Run relays until ctx ends. It opens no connection but those to c.Gateway,
// resolves no name for the workload, and refuses a workload connection (closes
// it without reading from it) when the gateway cannot be reached or refuses the
// stream. It keeps no connection to the gateway for TCP, so it recovers by
// itself when the gateway restarts; the stream for DNS over UDP is opened again
// with the next query.
//
// When ctx ends every stream is cut and Run returns an error wrapping
// ctx.Err(). It returns an error wrapping [ErrInvalidConfig] for a
// configuration it refuses, and the error of a listener that cannot be opened
// or that closed by itself.
func Run(ctx context.Context, c ClientConfig) error {
	c, err := c.withDefaults()
	if err != nil {
		return err
	}
	cl := &client{ClientConfig: c, slots: make(chan struct{}, c.MaxStreams)}

	type port struct {
		service Service
		l       net.Listener
	}
	var ports []port
	var udp net.PacketConn
	closeAll := func() {
		for _, p := range ports {
			_ = p.l.Close()
		}
		if udp != nil {
			_ = udp.Close()
		}
	}
	defer closeAll()

	listen := func(s Service, n uint16) error {
		l, err := c.ListenStream(ctx, "tcp", netip.AddrPortFrom(c.Listen, n).String())
		if err != nil {
			return fmt.Errorf("relay: listen on TCP port %d: %w", n, err)
		}
		ports = append(ports, port{service: s, l: l})
		return nil
	}
	for _, n := range c.Ports {
		if err := listen(TCP, n); err != nil {
			return err
		}
	}
	if c.DNS {
		if err := listen(DNS, dnsPort); err != nil {
			return err
		}
		udp, err = c.ListenPacket(ctx, "udp", netip.AddrPortFrom(c.Listen, dnsPort).String())
		if err != nil {
			return fmt.Errorf("relay: listen on UDP port 53: %w", err)
		}
	}

	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := context.AfterFunc(runCtx, closeAll)
	defer stop()

	var wg sync.WaitGroup
	for _, p := range ports {
		wg.Go(func() { cancel(cl.accept(runCtx, &wg, p.l, p.service)) })
	}
	if udp != nil {
		wg.Go(func() { cancel(cl.serveUDP(runCtx, udp)) })
	}
	wg.Wait()

	if ctx.Err() != nil {
		return fmt.Errorf("relay: stopped: %w", ctx.Err())
	}
	return context.Cause(runCtx) //nolint:wrapcheck // the cause was wrapped by the listener that set it
}

// accept serves one listener until it is closed.
func (c *client) accept(ctx context.Context, wg *sync.WaitGroup, l net.Listener, s Service) error {
	failures := 0
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return fmt.Errorf("relay: accept: %w", err)
			}
			failures++
			c.Logger.WarnContext(ctx, "relay: accept failed", "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(acceptRetry(failures)):
			}
			continue
		}
		failures = 0
		select {
		case c.slots <- struct{}{}:
		default:
			c.Logger.WarnContext(ctx, "relay: too many streams, connection closed", "limit", c.MaxStreams)
			_ = conn.Close()
			continue
		}
		wg.Go(func() {
			defer func() { <-c.slots }()
			c.handle(ctx, conn, s)
		})
	}
}

// handle relays one workload connection. Nothing is read from it before the
// gateway has accepted the stream.
func (c *client) handle(ctx context.Context, conn net.Conn, s Service) {
	defer func() { _ = conn.Close() }()
	local, err := netip.ParseAddrPort(conn.LocalAddr().String())
	if err != nil {
		c.Logger.WarnContext(ctx, "relay: connection without a local address", "error", err)
		return
	}
	g, err := c.open(ctx, s, local)
	if err != nil {
		c.Logger.WarnContext(ctx, "relay: stream not opened", "service", s.String(), "local", local, "error", err)
		return
	}
	defer g.close()
	c.pipe(ctx, conn, g)
}

// stream is an accepted connection to the gateway.
type stream struct {
	*tls.Conn

	raw *watchedConn
}

// Read returns io.EOF only for a stream the gateway ended with close_notify.
func (s *stream) Read(b []byte) (int, error) {
	n, err := s.Conn.Read(b)
	return n, s.raw.end(err)
}

// close ends the stream in order, with close_notify.
func (s *stream) close() { _ = s.Close() }

// abort cuts the stream without close_notify, so that the gateway does not take
// it for a complete one.
func (s *stream) abort() { _ = s.raw.Close() }

var (
	errRefused = errors.New("relay: the gateway refused the stream")
	errToken   = errors.New("relay: no token")
)

// token calls the Token source. Its error is dropped: it may quote the secret.
func (c *client) token(ctx context.Context) (token string, err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("%w: the source panicked", errToken)
		}
	}()
	token, err = c.Token(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("%w: %w", errToken, ctx.Err())
		}
		return "", fmt.Errorf("%w: the source failed", errToken)
	}
	return token, nil
}

// open dials the gateway and gets one stream accepted, within the handshake
// timeout.
func (c *client) open(ctx context.Context, s Service, local netip.AddrPort) (*stream, error) {
	ctx, cancel := context.WithTimeout(ctx, c.HandshakeTimeout)
	defer cancel()

	token, err := c.token(ctx)
	if err != nil {
		return nil, err
	}
	b, err := appendFrame(nil, frame{service: s, local: local, token: token})
	if err != nil {
		return nil, err
	}
	raw, err := c.Dial(ctx, "tcp", c.Gateway)
	if err != nil {
		return nil, fmt.Errorf("relay: dial the gateway: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	watched := &watchedConn{Conn: raw}
	g := &stream{Conn: tls.Client(watched, c.TLS), raw: watched}
	err = g.greet(ctx, b)
	if !stop() && err == nil {
		err = fmt.Errorf("relay: handshake: %w", ctx.Err())
	}
	if err != nil {
		g.abort()
		return nil, err
	}
	return g, nil
}

// greet does the TLS handshake, sends the frame and reads the reply.
func (s *stream) greet(ctx context.Context, frame []byte) error {
	if err := s.HandshakeContext(ctx); err != nil {
		return fmt.Errorf("relay: TLS handshake: %w", err)
	}
	if _, err := s.Write(frame); err != nil {
		return fmt.Errorf("relay: send frame: %w", err)
	}
	var reply [1]byte
	if _, err := io.ReadFull(s, reply[:]); err != nil {
		return fmt.Errorf("relay: read reply: %w", err)
	}
	if reply[0] != replyAccepted {
		return errRefused
	}
	return nil
}
