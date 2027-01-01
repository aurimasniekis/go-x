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

	// Sources adds networks whose addresses may use the relay, beside the
	// network of Listen on its interface: for workloads behind a router. A
	// prefix of length 0 is refused.
	Sources []netip.Prefix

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

	// MaxOpening bounds the streams that are being opened at once: dialed and
	// not yet accepted by the gateway. Further connections wait their turn for
	// at most half of HandshakeTimeout, so that a stream that is opened has at
	// least the other half to be accepted in. It keeps one busy workload from taking all the
	// places of a gateway that other relays use too. The stream for DNS over
	// UDP does not count. Default 32.
	MaxOpening int

	// DNSStreamAge is how long the stream for DNS over UDP is used before a new
	// one, with a new token, takes its place. Default 5 minutes.
	DNSStreamAge time.Duration

	// Logger receives failures. A warning that repeats is written once a
	// minute, with a count. Default: none. Tokens are never logged, and neither
	// is the error a failing Token returns.
	Logger *slog.Logger

	// Dial connects to Gateway and is used for nothing else. Default: a
	// net.Dialer.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)

	// ListenStream opens the TCP listeners. The default, on Linux, binds each
	// socket to the interface that holds Listen, so that a packet arriving on
	// another interface is not accepted and no answer leaves by another one. A
	// replacement has to guarantee the same; the relay cannot check it. It must
	// also report an IP address as RemoteAddr of its connections. On other
	// systems Run has no default and requires ListenStream, and ListenPacket if
	// DNS is set.
	ListenStream func(ctx context.Context, network, address string) (net.Listener, error)

	// ListenPacket opens the UDP socket for DNS. The default and what a
	// replacement has to guarantee are those of ListenStream: only datagrams
	// that arrived on the workload's interface, and nothing sent by another.
	// This matters most here, since the source of a datagram can be forged.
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
	case c.MaxOpening < 0:
		return invalid("negative opening limit")
	case c.DNSStreamAge < 0:
		return invalid("negative DNS stream age")
	}
	// A relay that is its own gateway would connect to itself.
	if ip, err := netip.ParseAddr(host); err == nil && ip.Unmap().WithZone("") == c.Listen.WithZone("") {
		n, _ := strconv.ParseUint(port, 10, 16)
		if slices.Contains(c.Ports, uint16(n)) || (c.DNS && n == dnsPort) {
			return invalid("gateway %q is the relay itself", c.Gateway)
		}
	}
	c.Sources = slices.Clone(c.Sources)
	for i, p := range c.Sources {
		if !p.IsValid() || p.Bits() == 0 {
			return invalid("source prefix %s", p)
		}
		c.Sources[i] = p.Masked()
	}
	if c.MaxOpening == 0 {
		c.MaxOpening = defaultMaxOpening
	}
	if c.DNSStreamAge == 0 {
		c.DNSStreamAge = defaultDNSStreamAge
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
	return c, nil
}

// confine restricts c to the interface that holds Listen: it returns that
// interface and the networks that may use the relay, and makes the default
// sockets listen on that interface only. supported says whether this system can
// do the latter.
func (c *ClientConfig) confine(all []netInterface, supported bool) (netInterface, []netip.Prefix, error) {
	device, network, err := findInterface(all, c.Listen)
	if err != nil {
		return netInterface{}, nil, err
	}
	needStream, needPacket := c.ListenStream == nil, c.DNS && c.ListenPacket == nil
	if !supported && (needStream || needPacket) {
		return netInterface{}, nil, fmt.Errorf("%w: sockets cannot be bound to an interface on this system, set ListenStream and ListenPacket", ErrInvalidConfig)
	}
	lc := &net.ListenConfig{Control: bindToDevice(device)}
	// A multipath TCP socket need not pass the binding on to its subflows.
	lc.SetMultipathTCP(false)
	if needStream {
		c.ListenStream = lc.Listen
	}
	if c.ListenPacket == nil {
		c.ListenPacket = lc.ListenPacket
	}
	at := slices.IndexFunc(all, func(i netInterface) bool { return i.name == device })
	return all[at], append([]netip.Prefix{network}, c.Sources...), nil
}

// from reports whether a peer is in one of the networks that may use the relay.
func from(allowed []netip.Prefix, a net.Addr) bool {
	if a == nil {
		return false
	}
	peer, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return false
	}
	addr := peer.Addr().Unmap().WithZone("")
	return slices.ContainsFunc(allowed, func(p netip.Prefix) bool { return p.Contains(addr) })
}

type client struct {
	ClientConfig

	slots   chan struct{}
	opening chan struct{}
	allowed []netip.Prefix
	warn    *summary
}

// Run relays until ctx ends. It serves the interface that holds c.Listen and
// no other: its sockets are bound to it (see ListenStream), and connections and
// datagrams from outside the network of c.Listen on it, and outside Sources,
// are dropped. If there is not exactly one such interface, or a socket cannot
// be bound, Run does not start. Every 5 seconds it looks whether that interface
// is still there: one that is gone or was recreated leaves the sockets silent,
// so Run then returns, for a supervisor to start it again. It opens no connection but those to c.Gateway,
// resolves no name for the workload, and refuses a workload connection (closes
// it without reading from it) when the gateway cannot be reached or refuses the
// stream. It keeps no connection to the gateway for TCP, so it recovers by
// itself when the gateway restarts; the stream for DNS over UDP is opened again
// with the next query.
//
// When ctx ends every stream is cut and Run returns an error wrapping
// ctx.Err(). It returns an error wrapping [ErrInvalidConfig] for a
// configuration it refuses or a listen address it cannot confine itself to, one
// wrapping [ErrInterfaceLost] when the interface is lost, and
// the error of a listener that cannot be opened or that closed by itself.
func Run(ctx context.Context, c ClientConfig) error {
	return run(ctx, c, systemInterfaces)
}

// run is Run with the source of the interface list given.
func run(ctx context.Context, c ClientConfig, list func() ([]netInterface, error)) error {
	c, err := c.withDefaults()
	if err != nil {
		return err
	}
	interfaces, err := list()
	if err != nil {
		return err
	}
	device, allowed, err := c.confine(interfaces, canBindDevice)
	if err != nil {
		return err
	}
	cl := &client{
		ClientConfig: c,
		slots:        make(chan struct{}, c.MaxStreams),
		opening:      make(chan struct{}, c.MaxOpening),
		allowed:      allowed,
		warn:         newSummary(c.Logger),
	}
	defer cl.warn.close()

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
	wg.Go(func() { cancel(cl.watch(runCtx, device, list)) })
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
			c.warn.warn("relay: accept failed", "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(acceptRetry(failures)):
			}
			continue
		}
		failures = 0
		if !from(c.allowed, conn.RemoteAddr()) {
			c.warn.warn("relay: connection from outside the listen network reset", "remote", conn.RemoteAddr())
			reset(conn)
			continue
		}
		select {
		case c.slots <- struct{}{}:
		default:
			c.warn.warn("relay: too many streams, connection closed", "limit", c.MaxStreams)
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
	g, err := c.open(ctx, s, local, c.opening)
	if err != nil {
		c.warn.warn("relay: stream not opened", "service", s.String(), "local", local, "error", err)
		// A refusal must not look like an empty answer.
		reset(conn)
		return
	}
	defer g.close()
	c.pipe(ctx, conn, g)
}

// reset closes a workload connection so that it sees an error, not an end.
func reset(c net.Conn) {
	if t, ok := c.(interface{ SetLinger(sec int) error }); ok {
		_ = t.SetLinger(0)
	}
	_ = c.Close()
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
// timeout. A gate that is not nil bounds how many do so at once; the wait for a
// turn takes half of the timeout at most, so that no attempt is started that
// would be given up while the gateway is still busy with it.
func (c *client) open(ctx context.Context, s Service, local netip.AddrPort, gate chan struct{}) (*stream, error) {
	ctx, cancel := context.WithTimeout(ctx, c.HandshakeTimeout)
	defer cancel()
	if gate != nil {
		turn, done := context.WithTimeout(ctx, c.HandshakeTimeout/2)
		defer done()
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		case <-turn.Done():
			return nil, fmt.Errorf("relay: waiting to open a stream: %w", turn.Err())
		}
	}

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
