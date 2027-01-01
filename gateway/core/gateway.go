package gateway

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/netpolicy"
)

// Gateway is a deciding forward proxy. Use it as the whole handler of an
// [http.Server]: a router in front of it would rewrite or refuse proxy
// requests. [Gateway.ServeTransparent] serves clients that know of no proxy. The zero Gateway refuses every request. A Gateway is safe for
// concurrent use and must not be copied.
type Gateway struct {
	auth              Authenticator
	connAuth          ConnAuthenticator
	opaqueHello       bool
	decider           Decider
	credentials       Credentials
	classifier        Classifier
	certificates      Certificates
	mode              TLSMode
	excepted          func(Operation) bool
	ipLiterals        bool
	netPolicy         netpolicy.Policy
	resolver          Resolver
	audit             *audit.Recorder
	observe           func(Summary)
	log               *slog.Logger
	clock             clock.Clock
	challenge         string
	maxFlows          int
	maxTotalFlows     int
	maxBody           int64
	maxBuffered       int64
	revalidate        time.Duration
	decideTimeout     time.Duration
	idleTimeout       time.Duration
	headerTimeout     time.Duration
	credentialHeaders []string
	sweepDeadline     time.Duration
	readHeaderTimeout time.Duration
	maxAuthenticating int

	unauditedCredentials bool
	self                 selfAddresses

	// pooled reuses upstream connections; single does not, for requests
	// that carry the client's own credentials.
	pooled, single *http.Transport

	auditLost atomic.Uint64
	active    sync.WaitGroup // handlers, tunnels included

	mu           sync.Mutex
	flows        map[*flow]struct{}
	perIdentity  map[string]int
	generation   uint64
	invalidated  chan struct{} // closed and replaced by Invalidate
	sweep        chan struct{}
	draining     bool
	servers      map[*http.Server]struct{}  // of inspected connections
	listeners    map[*net.Listener]struct{} // of transparent listeners
	closing      chan struct{}              // closed by Shutdown
	forced       bool                       // Shutdown has cut what was open
	disconnects  uint64
	disconnected map[string]uint64   // identity to the last disconnects value
	attempts     map[*attempt]uint64 // running authentications

	authenticating int // connections the ConnAuthenticator has not answered for
}

// New returns a Gateway. Without [WithAuthenticator] and [WithDecider] it
// refuses every request. It returns an error wrapping [ErrInvalidOption] for a
// bad option.
func New(opts ...Option) (*Gateway, error) {
	g := &Gateway{
		sweepDeadline:     defaultSweepDeadline,
		readHeaderTimeout: defaultReadHeader,

		resolver:      net.DefaultResolver,
		log:           slog.New(slog.DiscardHandler),
		clock:         clock.System(),
		challenge:     defaultChallenge,
		maxFlows:      defaultMaxFlows,
		maxTotalFlows: defaultMaxTotalFlows,

		maxAuthenticating: defaultMaxAuthenticating,
		maxBody:           defaultMaxBody,
		maxBuffered:       defaultMaxBuffered,
		revalidate:        defaultRevalidate,
		decideTimeout:     defaultDecideTimeout,
		idleTimeout:       defaultIdleTimeout,
		headerTimeout:     defaultHeaderTimeout,
	}
	for _, o := range opts {
		if o == nil {
			return nil, fmt.Errorf("%w: nil option", ErrInvalidOption)
		}
		if err := o(g); err != nil {
			return nil, err
		}
	}
	transport, err := g.newTransport()
	if err != nil {
		return nil, err
	}
	g.pooled = transport
	g.single = transport.Clone()
	g.single.DisableKeepAlives = true
	return g, nil
}

func (g *Gateway) newTransport() (*http.Transport, error) {
	var roots *x509.CertPool
	if len(g.netPolicy.ExtraRoots) > 0 {
		pool, err := x509.SystemCertPool()
		if err != nil {
			return nil, fmt.Errorf("gateway: load system roots: %w", err)
		}
		for _, c := range g.netPolicy.ExtraRoots {
			pool.AddCert(c)
		}
		roots = pool
	}
	return &http.Transport{
		DialContext:            g.dial,
		TLSClientConfig:        &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:      true,
		DisableCompression:     true,
		MaxIdleConnsPerHost:    8,
		IdleConnTimeout:        90 * time.Second,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  g.headerTimeout,
		MaxResponseHeaderBytes: 1 << 20,
	}, nil
}

// ServeHTTP handles a proxy request: CONNECT, or a plain HTTP request with an
// absolute URL. Anything else is refused.
//
// A cut response ends with a panic of [http.ErrAbortHandler], which the server
// handles, so that the client does not take it for a complete one.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	started := g.now()
	g.learn(r)
	if !g.begin() {
		g.refuse(w, &flowInfo{started: started, request: r}, refuseShutdown())
		return
	}
	defer g.active.Done()

	// The attempt is open until the flow is registered, so that a Disconnect
	// that arrives in between is not lost.
	a := g.beginAttempt()
	defer g.endAttempt(a)

	info := &flowInfo{started: started, request: r}
	id, ref := g.authenticate(r)
	if ref != nil {
		g.refuse(w, info, ref)
		return
	}
	info.identity = id
	if r.Method == http.MethodConnect {
		g.serveConnect(w, r, info, a)
		return
	}
	g.serveProxy(w, r, info, a)
}

// Serving tells the gateway an address it is served on, so that no client can
// reach it through itself and be judged as another client. An unspecified IP,
// as of a listener on ":3128", stands for every address of this machine.
//
// Call Serving for every listener before it accepts. As a fallback the gateway
// also learns the local address of each request's connection, and then refuses
// that port on every address of this machine. That does not cover a listener
// that has had no request, nor one that reports another address than its own,
// such as a PROXY protocol listener, which reports the load balancer's. An
// address that is not TCP is ignored.
func (g *Gateway) Serving(address net.Addr) {
	tcp, ok := address.(*net.TCPAddr)
	if !ok {
		return
	}
	if g.self.add(tcp.AddrPort()) && g.pooled != nil {
		// A connection from before is not checked again.
		g.pooled.CloseIdleConnections()
	}
}

// learn takes the address a request arrived on.
func (g *Gateway) learn(r *http.Request) {
	tcp, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if !ok {
		return
	}
	// A listener may be on every address, which the connection does not say.
	unspecified := netip.IPv4Unspecified()
	g.Serving(net.TCPAddrFromAddrPort(netip.AddrPortFrom(unspecified, tcp.AddrPort().Port())))
}

// Invalidate decides every open flow again and cuts those that are now
// refused. Call it when the policy changes. It does not wait: at most 16
// decisions run at once, and until a flow's turn it stays open.
func (g *Gateway) Invalidate() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.generation++
	if g.invalidated != nil {
		close(g.invalidated)
		g.invalidated = nil
	}
}

// Disconnect cuts every flow of the identity at once, without asking the
// Decider, also one that is still being authenticated, and returns how many
// open flows it cut. It does not keep the identity out afterwards: revoke it in
// the Authenticator first.
func (g *Gateway) Disconnect(identityID string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.attempts) > 0 {
		g.disconnects++
		if g.disconnected == nil {
			g.disconnected = map[string]uint64{}
		}
		g.disconnected[identityID] = g.disconnects
	}
	var theirs []*flow
	for f := range g.flows {
		if f.identity.ID == identityID {
			theirs = append(theirs, f)
		}
	}
	return cut(theirs, errDisconnected)
}

// Shutdown refuses new requests and waits until every flow has ended, tunnels
// and inspected connections included, which [http.Server.Shutdown] does not
// see. It closes the listeners of [Gateway.ServeTransparent] and the
// connections that have not named a server yet. Idle inspected and plain HTTP
// connections are closed; tunnels and upgraded connections end only by
// themselves. It also ends the context of the connections that the
// [ConnAuthenticator] has not answered for yet, and refuses them.
// When ctx ends first, Shutdown cuts what is left, waits for it to return and
// returns an error wrapping ctx's. It relies on the Authenticator, ConnAuthenticator,
// Decider and Credentials returning when their context ends. Call it together with the
// server's own Shutdown.
func (g *Gateway) Shutdown(ctx context.Context) error {
	g.mu.Lock()
	if !g.draining && g.closing != nil {
		close(g.closing)
	}
	g.draining = true
	for l := range g.listeners {
		_ = (*l).Close()
	}
	servers := make([]*http.Server, 0, len(g.servers))
	for s := range g.servers {
		servers = append(servers, s)
	}
	g.mu.Unlock()

	var draining sync.WaitGroup
	for _, s := range servers {
		draining.Go(func() {
			if err := s.Shutdown(ctx); err != nil {
				g.log.Debug("gateway: drain inspected connection", slog.Any("error", err))
			}
		})
	}
	done := make(chan struct{})
	go func() {
		g.active.Wait()
		close(done)
	}()

	var result error
	select {
	case <-done:
	case <-ctx.Done():
		result = fmt.Errorf("gateway: shutdown: %w", ctx.Err())
		g.mu.Lock()
		g.forced = true
		for f := range g.flows {
			f.cancel(errShutdown)
		}
		g.mu.Unlock()
		<-done
	}
	draining.Wait()
	if g.pooled != nil {
		g.pooled.CloseIdleConnections()
		g.single.CloseIdleConnections()
	}
	return result
}

// Stats is a snapshot of a Gateway.
type Stats struct {
	// Flows is the number of open flows.
	Flows int
	// Pending is the number of open flows that run under a decision made
	// before the latest Invalidate and have not been decided again. When it
	// is zero, no open flow runs on an older decision. A connection that has
	// not been decided yet is not counted: nothing runs on it.
	Pending int
	// AuditLost counts audit events that could not be written.
	AuditLost uint64
}

// Stats returns the current counts.
func (g *Gateway) Stats() Stats {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := Stats{Flows: len(g.flows), AuditLost: g.auditLost.Load()}
	for f := range g.flows {
		if f.running && f.generation != g.generation {
			s.Pending++
		}
	}
	return s
}

// now returns the time, also on the zero Gateway.
func (g *Gateway) now() time.Time {
	if g.clock == nil {
		return clock.System().Now()
	}
	return g.clock.Now()
}

func (g *Gateway) begin() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.draining {
		return false
	}
	g.active.Add(1)
	return true
}

func (g *Gateway) authenticate(r *http.Request) (Identity, *refusal) {
	if g.auth == nil {
		return Identity{}, refuseUnauthenticated()
	}
	id, err := g.auth.Authenticate(r.Context(), r)
	switch {
	case err != nil:
		if g.log != nil {
			g.log.Debug("gateway: authentication refused", slog.Any("error", err))
		}
		return Identity{}, refuseUnauthenticated()
	case id.ID == "", !id.ExpiresAt.IsZero() && !id.ExpiresAt.After(g.now()):
		return Identity{}, refuseUnauthenticated()
	}
	return id, nil
}

// newFlowID returns a unique flow ID.
func newFlowID() string { return "flw_" + strings.ToLower(rand.Text()) }
