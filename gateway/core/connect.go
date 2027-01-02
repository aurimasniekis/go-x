package gateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/netpolicy"
)

const (
	connectReply   = "HTTP/1.1 200 Connection established\r\n\r\n"
	maxHeaderBytes = 64 << 10
	maxStreams     = 100
)

// front is the listener side of one connection: how it is refused before it is
// taken over, and how it is taken over. The flow, its decisions and its limits
// do not depend on how the client arrived.
type front interface {
	write(ref *refusal)
	accept() (net.Conn, error)
}

// responseFront is a client of the explicit proxy.
type responseFront struct {
	g *Gateway
	w http.ResponseWriter
}

func (f responseFront) write(ref *refusal) { f.g.writeRefusal(f.w, ref) }

// accept takes over the client connection and answers the CONNECT.
func (f responseFront) accept() (net.Conn, error) {
	conn, rw, err := http.NewResponseController(f.w).Hijack()
	if err != nil {
		return nil, fmt.Errorf("gateway: hijack: %w", err)
	}
	// The server's own deadlines do not apply to what follows.
	err = conn.SetDeadline(time.Time{})
	if err == nil {
		_, err = io.WriteString(conn, connectReply)
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("gateway: accept CONNECT: %w", err)
	}
	if rw.Reader.Buffered() > 0 {
		return &bufferedConn{Conn: conn, r: rw.Reader}, nil
	}
	return conn, nil
}

// serveConnect handles a CONNECT of the explicit proxy.
func (g *Gateway) serveConnect(w http.ResponseWriter, r *http.Request, info *flowInfo, a *attempt) {
	info.op = Operation{Identity: info.identity, Protocol: ProtocolConnect, Entry: EntryProxy}
	client := responseFront{g, w}
	if r.ProtoMajor != 1 {
		g.deny(client, info, refuseConnectVersion())
		return
	}
	to, err := parseAuthority(r.RequestURI, 0)
	if err != nil {
		g.deny(client, info, refuseHost())
		return
	}
	g.connect(r.Context(), client, info, a, to)
}

// connect runs a connection to one destination as a tunnel or inspected.
// parent is the context its flow ends with.
func (g *Gateway) connect(parent context.Context, client front, info *flowInfo, a *attempt, to authority) {
	info.op.Host, info.op.Port = to.host, to.port
	if to.ip && !g.ipLiterals {
		g.deny(client, info, refuseIPLiteral())
		return
	}
	f, ref := g.open(parent, info.identity, a)
	if ref != nil {
		g.deny(client, info, ref)
		return
	}
	defer g.close(f)
	g.connectFlow(client, info, f, to)
}

// connectFlow decides an open connection flow and runs it. It is the one place
// a tunnel starts.
func (g *Gateway) connectFlow(client front, info *flowInfo, f *flow, to authority) {
	info.op.Host, info.op.Port = to.host, to.port
	info.op.FlowID = f.id
	if to.ip && !g.ipLiterals {
		g.deny(client, info, refuseIPLiteral())
		return
	}
	// A forwarded connection is never inspected, so it is a tunnel or
	// nothing, and needs what every tunnel needs.
	forwarded := info.op.Entry == EntryForward
	info.op.WillInspect = !forwarded && g.alwaysInspects(info.op)

	// The connection is decided before a certificate is asked for or an
	// upstream is contacted.
	d, ref := g.authorize(f, info.op)
	info.verdict = d.verdict
	switch {
	case ref != nil:
		g.deny(client, info, ref)
	case g.tunnels(info.op, d.verdict) && (!forwarded || !g.alwaysInspects(info.op)):
		switch {
		case !tunnelCarries(d.verdict):
			g.deny(client, info, refuseTunnelRules())
		case info.hidden && !g.opaqueHello:
			g.deny(client, info, refuseHiddenName())
		default:
			d.tunnel = true
			f.run(d)
			g.serveTunnel(client, info, f, to, d)
		}
	case forwarded || g.mode == TLSDisabled || g.mode == TLSPassthrough:
		g.deny(client, info, refuseTunnel())
	default:
		// The connection itself uses no credential.
		info.verdict.Credential = ""
		f.run(d)
		g.serveInspected(client, info, f, to)
	}
}

// alwaysInspects reports a CONNECT that is inspected whatever the Verdict
// says.
func (g *Gateway) alwaysInspects(op Operation) bool {
	return g.mode == TLSRequired && (g.excepted == nil || !g.excepted(op))
}

// stillExcepted asks the configuration again about an open tunnel. A panic in
// the tunnel exceptions cuts it.
func (g *Gateway) stillExcepted(op Operation) (excepted bool) {
	defer func() {
		if p := recover(); p != nil {
			g.log.Warn("gateway: tunnel exceptions panicked", slog.String("flow", op.FlowID))
			excepted = false
		}
	}()
	return !g.alwaysInspects(op)
}

// tunnels reports whether an allowed CONNECT is tunneled: always by the
// Verdict's word.
func (g *Gateway) tunnels(op Operation, v Verdict) bool {
	return v.Passthrough && !op.WillInspect
}

// tunnelCarries reports whether a tunnel can do what the Verdict asks.
func tunnelCarries(v Verdict) bool {
	return v.Credential == "" && v.MaxBody == 0 && v.MaxResponse == 0 &&
		v.RequestHeaders.empty() && v.ResponseHeaders.empty()
}

// bufferedConn reads what the server had already read from the client.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

// Read reads the buffered bytes first and then the connection itself: through
// the server's reader, the end of the client's input would end the context of
// its request. A net.Conn returns io.EOF as it is.
func (c *bufferedConn) Read(p []byte) (int, error) {
	if c.r.Buffered() > 0 {
		return c.r.Read(p) //nolint:wrapcheck // see above
	}
	return c.Conn.Read(p) //nolint:wrapcheck // see above
}

// CloseWrite half closes the connection.
func (c *bufferedConn) CloseWrite() error { return closeWrite(c.Conn) }

// Abort ends the connection as a failure.
func (c *bufferedConn) Abort() error {
	abort(c.Conn)
	return nil
}

func closeWrite(c io.Closer) error {
	var err error
	if hc, ok := c.(interface{ CloseWrite() error }); ok {
		err = hc.CloseWrite()
	} else {
		err = c.Close()
	}
	if err != nil {
		return fmt.Errorf("gateway: close write: %w", err)
	}
	return nil
}

// serveTunnel copies bytes between the client and the host until both sides
// are done or the flow is cut.
func (g *Gateway) serveTunnel(front front, info *flowInfo, f *flow, to authority, d decision) {
	if !g.recordStart(f.ctx, info) {
		g.deny(front, info, refuseAudit())
		return
	}
	defer g.endUnfinished(f.ctx, info)
	end := func(s Summary) { g.recordEnd(f.ctx, info, s) }
	fail := func(ref *refusal) {
		front.write(ref)
		end(Summary{Status: ref.status, Code: ref.code})
	}
	f.sent.Store(true)
	upstream, err := g.dial(f.ctx, "tcp", net.JoinHostPort(to.host, portString(to.port)))
	if err != nil {
		switch {
		case f.ctx.Err() != nil:
			fail(refusalFor(context.Cause(f.ctx)))
		case errors.Is(err, netpolicy.ErrBlockedAddress):
			fail(refuseAddress())
		default:
			g.log.Warn("gateway: tunnel", slog.String("flow", f.id), slog.Any("error", err))
			fail(refuseUpstream())
		}
		return
	}
	defer func() { _ = upstream.Close() }()
	if f.ctx.Err() != nil {
		fail(refusalFor(context.Cause(f.ctx)))
		return
	}
	client, err := front.accept()
	if err != nil {
		g.log.Warn("gateway: tunnel", slog.String("flow", f.id), slog.Any("error", err))
		end(Summary{Code: lostClient(f)})
		return
	}
	defer func() { _ = client.Close() }()

	sent, received, code := g.splice(f, client, upstream, nil)
	end(Summary{Status: http.StatusOK, Code: code, Sent: sent, Received: received})
}

// serveInspected terminates TLS on the connection and serves the requests in
// it. The connection has been allowed.
func (g *Gateway) serveInspected(front front, info *flowInfo, f *flow, to authority) {
	certificate, err := g.certificate(f.ctx, info.identity.Tenant, to.host)
	if err != nil {
		ref := refuseNoInspection()
		if f.ctx.Err() != nil {
			ref = refusalFor(context.Cause(f.ctx))
		} else {
			g.log.Warn("gateway: issue certificate", slog.String("flow", f.id), slog.Any("error", err))
		}
		g.deny(front, info, ref)
		return
	}
	if !g.recordStart(f.ctx, info) {
		g.deny(front, info, refuseAudit())
		return
	}
	defer g.endUnfinished(f.ctx, info)
	config := &tls.Config{
		Certificates: []tls.Certificate{*certificate},
		NextProtos:   []string{"h2", "http/1.1"},
		MinVersion:   tls.VersionTLS12,
	}
	protocols := &http.Protocols{}
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	identity, entry := info.identity, info.op.Entry
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			g.serveInner(w, r, identity, entry, to)
		}),
		TLSConfig:         config,
		Protocols:         protocols,
		HTTP2:             &http.HTTP2Config{MaxConcurrentStreams: maxStreams},
		ReadHeaderTimeout: g.readHeaderTimeout,
		IdleTimeout:       g.idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(g.log.Handler(), slog.LevelDebug),
	}
	if !g.addServer(server) {
		// Shutdown started while the start was being recorded: this flow
		// ends, it is not refused.
		ref := refuseShutdown()
		front.write(ref)
		g.recordEnd(f.ctx, info, Summary{Status: ref.status, Code: ref.code})
		return
	}
	defer g.removeServer(server)

	client, err := front.accept()
	if err != nil {
		g.log.Warn("gateway: inspect", slog.String("flow", f.id), slog.Any("error", err))
		g.recordEnd(f.ctx, info, Summary{Code: lostClient(f)})
		return
	}
	code := g.serveOn(f, server, client, tls.Server(client, config))
	_ = client.Close()
	g.recordEnd(f.ctx, info, Summary{Status: http.StatusOK, Code: code})
}

// serveOn runs server on one connection until the connection ends, also one
// that a handler took over, or f is cut. client is the connection under served.
// The code is not empty when the flow was cut.
//
//nolint:contextcheck,nolintlint // f.ctx is the connection's context
func (g *Gateway) serveOn(f *flow, server *http.Server, client, served net.Conn) (code string) {
	gone, finished := make(chan struct{}), make(chan struct{})
	var (
		once     sync.Once
		hijacked atomic.Bool
	)
	listener := &oneListener{closed: make(chan struct{}), conn: served, addr: client.LocalAddr()}
	handler := server.Handler
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A connection that was taken over carries no further request.
		defer func() {
			if hijacked.Load() {
				close(finished)
			}
		}()
		handler.ServeHTTP(w, r)
	})
	server.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateHijacked {
			hijacked.Store(true)
		}
		if s == http.StateClosed || s == http.StateHijacked {
			once.Do(func() {
				close(gone)
				_ = listener.Close()
			})
		}
	}
	// The requests in the connection get a context of their own, so that they
	// can be ended before the connection is.
	requests, end := context.WithCancelCause(f.ctx)
	defer end(nil)
	server.BaseContext = func(net.Listener) context.Context { return requests }
	var closed sync.WaitGroup
	closed.Add(1)
	release := context.AfterFunc(f.ctx, func() {
		defer closed.Done()
		// f.ctx is done before the cut has reached the requests. A request
		// whose connection ends first records that its client left. end
		// returns only once they are all cut, also when the cancellation of
		// f.ctx is doing that.
		end(context.Cause(f.ctx))
		// A connection that was taken over belongs to its handler's flow,
		// which is cut with this one.
		if !hijacked.Load() {
			abort(client)
		}
		_ = server.Close()
	})
	// The connection's end closes the listener, which ends Serve.
	ended := server.Serve(listener)
	if listener.taken.Load() {
		<-gone
		if hijacked.Load() {
			<-finished
		}
	} else {
		// Shut down before the connection was accepted.
		_ = client.Close()
	}
	if !errors.Is(ended, net.ErrClosed) && !errors.Is(ended, http.ErrServerClosed) {
		g.log.Debug("gateway: serve connection", slog.String("flow", f.id), slog.Any("error", ended))
	}
	if f.ctx.Err() != nil {
		code = causeCode(context.Cause(f.ctx))
	}
	if !release() {
		closed.Wait()
	}
	return code
}

// certificate asks for the certificate of a host, within the decide timeout.
func (g *Gateway) certificate(ctx context.Context, tenant, host string) (*tls.Certificate, error) {
	if g.certificates == nil {
		return nil, errNoCertificates
	}
	ctx, cancel := context.WithTimeout(ctx, g.decideTimeout)
	defer cancel()
	c, err := g.certificates.Certificate(ctx, tenant, host)
	if err != nil {
		return nil, fmt.Errorf("gateway: certificate: %w", err)
	}
	if c == nil {
		return nil, errNoCertificate
	}
	return c, nil
}

// serveInner handles one request of an inspected connection.
func (g *Gateway) serveInner(w http.ResponseWriter, r *http.Request, id Identity, entry Entry, to authority) {
	info := &flowInfo{started: g.now(), request: r, identity: id}
	info.op = Operation{Identity: id, Protocol: ProtocolHTTP, Entry: entry, Scheme: "https", Host: to.host, Port: to.port, Inspected: true}
	if !g.begin() {
		g.refuse(w, info, refuseShutdown())
		return
	}
	defer g.active.Done()

	sameName := r.TLS != nil && r.TLS.ServerName == ""
	if !to.ip {
		name, _, err := normalizeName(serverName(r))
		sameName = err == nil && name == to.host
	}
	host, err := parseAuthority(r.Host, 443)
	if !sameName || err != nil || host.host != to.host || host.port != to.port {
		g.refuse(w, info, refuseMisdirected())
		return
	}
	if !strings.HasPrefix(r.RequestURI, "/") {
		g.refuse(w, info, refuseRequest())
		return
	}
	g.forward(r.Context(), w, r, info, nil, "https", to, r.RequestURI)
}

func serverName(r *http.Request) string {
	if r.TLS == nil {
		return ""
	}
	return r.TLS.ServerName
}

func (g *Gateway) addServer(s *http.Server) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.draining {
		return false
	}
	if g.servers == nil {
		g.servers = map[*http.Server]struct{}{}
	}
	g.servers[s] = struct{}{}
	return true
}

func (g *Gateway) removeServer(s *http.Server) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.servers, s)
}

// oneListener serves one connection.
type oneListener struct {
	conn   net.Conn
	addr   net.Addr
	closed chan struct{}
	once   sync.Once
	taken  atomic.Bool
}

// Accept returns the connection once and then waits for Close.
func (l *oneListener) Accept() (net.Conn, error) {
	if l.taken.CompareAndSwap(false, true) {
		return l.conn, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

// Close releases a waiting Accept.
func (l *oneListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

// Addr returns the connection's local address.
func (l *oneListener) Addr() net.Addr { return l.addr }
