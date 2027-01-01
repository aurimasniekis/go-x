package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	alertTimeout   = 5 * time.Second
	minAcceptDelay = 5 * time.Millisecond
	maxAcceptDelay = time.Second
)

// ConnAuthenticator establishes the identity of a connection that carries no
// proxy credentials, from where it arrived: the listener, the peer address, or
// what a wrapper such as a relay put on the connection. It must not read from
// or write to c.
//
// Any error refuses the connection, and so does an identity with an empty ID or
// one that has already expired. Implementations must be safe for concurrent use
// and must return when ctx ends, which it does after [WithDecideTimeout].
type ConnAuthenticator interface {
	AuthenticateConn(ctx context.Context, c net.Conn) (Identity, error)
}

// ConnAuthenticatorFunc is a function used as a [ConnAuthenticator].
type ConnAuthenticatorFunc func(ctx context.Context, c net.Conn) (Identity, error)

// AuthenticateConn calls f.
func (f ConnAuthenticatorFunc) AuthenticateConn(ctx context.Context, c net.Conn) (Identity, error) {
	return f(ctx, c)
}

// Service is what a transparent listener accepts on a port. There is no
// guessing: a connection that does not speak it is refused.
type Service uint8

// The services of a transparent listener.
const (
	// ServiceTLS takes the host from the server name (SNI) of the
	// ClientHello.
	ServiceTLS Service = iota + 1
	// ServiceHTTP is HTTP/1 without TLS; the host is the Host header.
	ServiceHTTP
)

// Transparent configures [Gateway.ServeTransparent]. Ports are the local ports
// of the accepted connections, which need not be the port the listener is bound
// to: a relay reports the port the client connected to.
type Transparent struct {
	// Services says what is served on a port. Nil means 443 for [ServiceTLS]
	// and 80 for [ServiceHTTP], without those that Forwards names; an empty
	// map means none.
	Services map[uint16]Service
	// Forwards sends the connections of a port to one fixed "host:port" as an
	// opaque tunnel, decided like a CONNECT.
	Forwards map[uint16]string
}

// listenerPlan is a checked Transparent.
type listenerPlan struct {
	services map[uint16]Service
	forwards map[uint16]authority
}

func planOf(t Transparent) (listenerPlan, error) {
	p := listenerPlan{services: maps.Clone(t.Services), forwards: map[uint16]authority{}}
	if t.Services == nil {
		p.services = map[uint16]Service{443: ServiceTLS, 80: ServiceHTTP}
		for port := range t.Forwards {
			delete(p.services, port)
		}
	}
	for port, s := range p.services {
		if port == 0 || s != ServiceTLS && s != ServiceHTTP {
			return p, fmt.Errorf("%w: service %d on port %d", ErrInvalidOption, s, port)
		}
	}
	for port, target := range t.Forwards {
		to, err := parseAuthority(target, 0)
		if err != nil || port == 0 {
			return p, fmt.Errorf("%w: forward of port %d to %q", ErrInvalidOption, port, target)
		}
		if _, both := p.services[port]; both {
			return p, fmt.Errorf("%w: port %d is a service and a forward", ErrInvalidOption, port)
		}
		p.forwards[port] = to
	}
	return p, nil
}

// ServeTransparent serves the connections of l, whose clients believe they talk
// to the origin: no proxy setting, no CONNECT, no proxy credentials. Identity
// comes from the [ConnAuthenticator] alone (see [WithConnAuthenticator]);
// without one every connection is closed. The destination is the name the
// client sent and the local port of the connection, and what t says for that
// port; a connection to any other port is closed. The address the client
// connected to is not used, and neither are IP addresses as names.
//
// A TLS connection is decided as a CONNECT is, before a certificate is asked
// for, and is then inspected or, with a Verdict that permits it, tunneled. A
// plain HTTP connection has each request decided on its own. A forwarded one is
// a tunnel or nothing. Such flows have [Operation.Entry] "transparent" or
// "forward"; [Gateway.Invalidate], [Gateway.Disconnect], [Gateway.CutWhere] and
// [Gateway.Shutdown] cover them.
//
// ServeTransparent always returns an error and closes l. When ctx ends, it cuts
// the connections of l, waits for them and returns an error wrapping ctx's.
// When l is closed, by the caller or by Shutdown, it returns an error wrapping
// [net.ErrClosed] at once; the connections go on, until ctx ends. It returns an
// error wrapping [ErrInvalidOption] for a t it cannot serve, and leaves l open
// then.
func (g *Gateway) ServeTransparent(ctx context.Context, l net.Listener, t Transparent) error {
	plan, err := planOf(t)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	g.Serving(l.Addr())
	added := &l
	if !g.addListener(added) {
		return fmt.Errorf("gateway: serve transparent: shutting down: %w", net.ErrClosed)
	}
	defer g.removeListener(added)

	// The connections end with ctx, not with this function.
	base, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	context.AfterFunc(ctx, func() {
		cancel(errShutdown)
		_ = l.Close()
	})

	var conns sync.WaitGroup
	delay := time.Duration(0)
	for {
		c, err := l.Accept()
		switch {
		case ctx.Err() != nil:
			if err == nil {
				_ = c.Close()
			}
			conns.Wait()
			return fmt.Errorf("gateway: serve transparent: %w", ctx.Err())
		case err != nil && passing(err) && g.clock != nil:
			delay = min(max(2*delay, minAcceptDelay), maxAcceptDelay)
			g.log.Warn("gateway: accept", slog.Any("error", err))
			select {
			case <-g.clock.After(delay):
			case <-ctx.Done():
			}
		case err != nil:
			return fmt.Errorf("gateway: accept: %w", err)
		case !g.begin():
			_ = c.Close()
		default:
			delay = 0
			conns.Go(func() {
				defer g.active.Done()
				g.serveConn(base, c, plan)
			})
		}
	}
}

// passing reports an Accept error that can end by itself.
func passing(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, syscall.ECONNABORTED)
}

// serveConn handles one connection of a transparent listener. It is one flow
// from the moment the client is known.
func (g *Gateway) serveConn(parent context.Context, c net.Conn, plan listenerPlan) {
	var cut bool
	defer func() {
		// net/http recovers a handler; here there is none to do it.
		if p := recover(); p != nil {
			g.log.Warn("gateway: connection panicked", slog.String("panic", fmt.Sprintf("%T", p)))
			abort(c)
			return
		}
		// A cut connection must not look like a finished one.
		if cut {
			abort(c)
			return
		}
		_ = c.Close()
	}()

	port := localPort(c.LocalAddr())
	forward, forwarded := plan.forwards[port]
	info := &flowInfo{started: g.now(), remote: c.RemoteAddr()}
	info.op = Operation{Entry: EntryTransparent, Port: port}
	if forwarded {
		info.op.Entry = EntryForward
	}
	client := &connFront{conn: c}

	a := g.beginAttempt()
	defer g.endAttempt(a)
	id, ref := g.authenticateConn(parent, c)
	if ref != nil {
		g.deny(client, info, ref)
		return
	}
	info.identity, info.op.Identity = id, id

	service := plan.services[port]
	switch {
	case forwarded:
		info.op.Protocol, info.op.Host, info.op.Port = ProtocolConnect, forward.host, forward.port
	case service == ServiceTLS:
		info.op.Protocol = ProtocolConnect
	case service == ServiceHTTP:
		info.op.Protocol = ProtocolHTTP
	default:
		g.deny(client, info, refuseService())
		return
	}
	opened, ref := g.open(parent, id, a)
	if ref != nil {
		g.deny(client, info, ref)
		return
	}
	defer func() {
		// A flow that was cut has a cause; one that ran to its end has none.
		cut = cutByGateway(context.Cause(opened.ctx))
		g.close(opened)
	}()
	g.describe(opened, info.op)

	switch {
	case forwarded:
		g.connectFlow(client, info, opened, forward)
	case service == ServiceTLS:
		g.serveHello(client, info, opened, port) //nolint:contextcheck // it uses the context of the flow
	default:
		g.serveHTTP(c, info, opened, port)
	}
}

func (g *Gateway) authenticateConn(ctx context.Context, c net.Conn) (id Identity, ref *refusal) {
	if g.connAuth == nil {
		return Identity{}, refuseUnauthenticated()
	}
	ctx, cancel := context.WithTimeout(ctx, g.decideTimeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			g.log.Warn("gateway: authenticator panicked", slog.String("panic", fmt.Sprintf("%T", p)))
			id, ref = Identity{}, refuseUnauthenticated()
		}
	}()
	id, err := g.connAuth.AuthenticateConn(ctx, c)
	switch {
	case err != nil:
		g.log.Debug("gateway: authentication refused", slog.Any("error", err))
		return Identity{}, refuseUnauthenticated()
	case ctx.Err() != nil, id.ID == "", !id.ExpiresAt.IsZero() && !id.ExpiresAt.After(g.now()):
		return Identity{}, refuseUnauthenticated()
	}
	return id, nil
}

// serveHello reads the ClientHello of a TLS connection, without answering it,
// and runs the connection to the server it names.
func (g *Gateway) serveHello(client *connFront, info *flowInfo, f *flow, port uint16) {
	c := client.conn
	// A cut and a shutdown end the wait for the hello.
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	closing := g.closingSignal()
	go func() {
		select {
		case <-closing:
			cancel()
		case <-ctx.Done():
		}
	}()
	// Network timeouts use the wall clock.
	_ = c.SetReadDeadline(time.Now().Add(g.readHeaderTimeout))
	interrupted := make(chan struct{})
	release := context.AfterFunc(ctx, func() {
		defer close(interrupted)
		_ = c.SetReadDeadline(aLongTimeAgo())
	})
	hello, err := readHello(c)
	if !release() {
		<-interrupted
	}
	client.tls = true
	switch {
	case f.ctx.Err() != nil:
		g.deny(client, info, refusalFor(context.Cause(f.ctx)))
		return
	case ctx.Err() != nil:
		g.deny(client, info, refuseShutdown())
		return
	case err != nil:
		g.log.Debug("gateway: ClientHello", slog.String("flow", f.id), slog.Any("error", err))
		g.deny(client, info, refuseHello())
		return
	case hello.serverName == "":
		g.deny(client, info, refuseNoServerName())
		return
	}
	name, ip, err := normalizeName(hello.serverName)
	switch {
	case err != nil:
		g.deny(client, info, refuseHost())
		return
	case ip:
		g.deny(client, info, refuseIPLiteral())
		return
	}
	client.replay = hello.read
	info.hidden = hello.hidden
	g.connectFlow(client, info, f, authority{host: name, port: port})
}

// serveHTTP serves the plain HTTP requests of a connection.
func (g *Gateway) serveHTTP(c net.Conn, info *flowInfo, f *flow, port uint16) {
	identity := info.identity
	protocols := &http.Protocols{}
	protocols.SetHTTP1(true)
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			g.serveOrigin(w, r, identity, port)
		}),
		Protocols:         protocols,
		ReadHeaderTimeout: g.readHeaderTimeout,
		IdleTimeout:       g.idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(g.log.Handler(), slog.LevelDebug),
		BaseContext:       func(net.Listener) context.Context { return f.ctx },
	}
	if !g.addServer(server) {
		return
	}
	defer g.removeServer(server)
	g.serveOn(f, server, c, c)
}

// serveOrigin handles one request of a plain HTTP connection, whose client
// believes it talks to the host it names.
func (g *Gateway) serveOrigin(w http.ResponseWriter, r *http.Request, id Identity, port uint16) {
	info := &flowInfo{started: g.now(), request: r, identity: id}
	info.op = Operation{Identity: id, Protocol: ProtocolHTTP, Entry: EntryTransparent, Scheme: "http", Port: port, Inspected: true}
	if !g.begin() {
		g.refuse(w, info, refuseShutdown())
		return
	}
	defer g.active.Done()

	if !strings.HasPrefix(r.RequestURI, "/") || r.Method == http.MethodConnect {
		g.refuse(w, info, refuseRequest())
		return
	}
	to, err := parseAuthority(r.Host, 80)
	switch {
	case err != nil:
		g.refuse(w, info, refuseHost())
		return
	case to.ip:
		info.op.Host, info.op.Port = to.host, to.port
		g.refuse(w, info, refuseIPLiteral())
		return
	case to.port != port:
		g.refuse(w, info, refuseMisdirected())
		return
	}
	g.forward(r.Context(), w, r, info, nil, "http", to, r.RequestURI)
}

// localPort is the port of a connection's local address, or 0.
func localPort(a net.Addr) uint16 {
	if t, ok := a.(*net.TCPAddr); ok {
		return t.AddrPort().Port()
	}
	if a == nil {
		return 0
	}
	p, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return 0
	}
	return p.Port()
}

// connFront is a client of a transparent or forwarding listener.
type connFront struct {
	conn   net.Conn
	tls    bool
	replay []byte
}

// write refuses. There is no HTTP to answer in: a TLS client gets an
// access_denied alert, and the connection is closed by its owner.
func (f *connFront) write(*refusal) {
	if !f.tls {
		return
	}
	_ = f.conn.SetWriteDeadline(time.Now().Add(alertTimeout))
	// A fatal alert record: access_denied.
	_, _ = f.conn.Write([]byte{21, 3, 3, 0, 2, 2, 49})
}

// accept gives the connection with what was already read of it in front.
func (f *connFront) accept() (net.Conn, error) {
	if err := f.conn.SetDeadline(time.Time{}); err != nil {
		return nil, fmt.Errorf("gateway: accept: %w", err)
	}
	return &replayConn{Conn: f.conn, replay: f.replay}, nil
}

// replayConn reads replay before the connection.
type replayConn struct {
	net.Conn
	replay []byte
}

// Read reads the replayed bytes first. A net.Conn returns io.EOF as it is.
func (c *replayConn) Read(p []byte) (int, error) {
	if len(c.replay) > 0 {
		n := copy(p, c.replay)
		c.replay = c.replay[n:]
		return n, nil
	}
	return c.Conn.Read(p) //nolint:wrapcheck // see above
}

// CloseWrite half closes the connection.
func (c *replayConn) CloseWrite() error { return closeWrite(c.Conn) }

// Abort ends the connection as a failure.
func (c *replayConn) Abort() error {
	abort(c.Conn)
	return nil
}

// abort ends a connection as a failure where the connection can tell the
// difference, as a relayed one can, and closes it otherwise.
func abort(c net.Conn) {
	if a, ok := c.(interface{ Abort() error }); ok {
		_ = a.Abort()
		return
	}
	_ = c.Close()
}

// addListener keeps a listener for Shutdown to close.
func (g *Gateway) addListener(l *net.Listener) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.draining {
		return false
	}
	if g.listeners == nil {
		g.listeners = map[*net.Listener]struct{}{}
	}
	g.listeners[l] = struct{}{}
	return true
}

func (g *Gateway) removeListener(l *net.Listener) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.listeners, l)
}

// closingSignal returns a channel that Shutdown closes.
func (g *Gateway) closingSignal() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing == nil {
		g.closing = make(chan struct{})
		if g.draining {
			close(g.closing)
		}
	}
	return g.closing
}
