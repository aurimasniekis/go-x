package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/credential/core"
	"github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/network/egress"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/policy/live"
	"github.com/aurimasniekis/go-x/policy/revisions"
	"github.com/aurimasniekis/go-x/redact"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/workload/identity"
)

// The approver group, and the one person in it. The page acts as this person:
// a real application takes the actor from its login.
const (
	approverGroup = "maintainers"
	approver      = "maria"
)

// followerName is the follower ID of the second gateway.
const followerName = "gateway-2"

// errConfig is a setting the program refuses to start with.
var errConfig = errors.New("invalid setting")

// Config says how a node runs.
type Config struct {
	// PageAddr and ProxyAddr are loopback addresses, such as "127.0.0.1:0".
	PageAddr, ProxyAddr string
	// Out is the directory the files for the workloads are written to.
	Out string
	// Follow is the page URL of another node whose documents this one serves.
	// Empty: this node keeps the documents itself.
	Follow string
	// FollowerToken is what a follower presents. A node without Follow serves
	// its documents to followers only when it is set.
	FollowerToken redact.Secret[string]
	// Logger gets what goes wrong. Default: nothing is logged.
	Logger *slog.Logger
	// Docker starts an ordinary container behind the gateway, on the engine
	// of DOCKER_HOST.
	Docker bool
	// NoNetwork, with Docker, runs one container without a network instead of
	// serving.
	NoNetwork bool
	// DockerGateway is the IPv4 address of this machine that containers
	// reach. Empty: found out from the engine.
	DockerGateway string

	// The rest is for tests; the program leaves it unset.
	times       timing
	wrapDecider func(gateway.Decider) gateway.Decider
	stored      func(audit.Event) // called for every event the store takes
	// wrapPage stands around the page's handler.
	wrapPage func(http.Handler) http.Handler
	// wrapAudit stands in front of the audit store.
	wrapAudit func(audit.Sink) audit.Sink
	// wrapTransport stands around a follower's connection to its source.
	wrapTransport func(http.RoundTripper) http.RoundTripper
	// containerHost stands for the Docker Engine, and image for the image.
	containerHost func(ctx context.Context, prefix, address string) (containerHost, error)
	image         string
}

// timing holds the intervals that bound what a node does. A zero field takes
// the default.
type timing struct {
	// accessAge and emergencyAge are how long a document may be used without
	// being confirmed. The emergency document gets the shorter one: a node
	// that cannot confirm it stops sooner. Open flows are decided again when
	// the first of the two would get too old, so they end by then as well.
	// Defaults: 30s and 15s.
	accessAge, emergencyAge time.Duration
	// drain bounds how long Close delivers what waits for the audit store.
	// Default: 5s.
	drain time.Duration
	// pages bounds how long Close waits for page requests that still run.
	// Default: 5s.
	pages time.Duration
}

func (t timing) withDefaults() timing {
	t.accessAge = cmp.Or(t.accessAge, 30*time.Second)
	t.emergencyAge = cmp.Or(t.emergencyAge, 15*time.Second)
	t.drain = cmp.Or(t.drain, 5*time.Second)
	t.pages = cmp.Or(t.pages, 5*time.Second)
	return t
}

// Node is one gateway process with everything around it.
type Node struct {
	cfg  Config
	name string // the follower ID
	log  *slog.Logger
	dir  string // databases; removed on Close

	audit      *auditPipeline
	identities *identity.Manager
	workloads  []*workload
	upstream   *upstream
	authority  *ca.Manager
	gateway    *gateway.Gateway
	// With Docker: who the containers are, and the one that was started.
	access    *access
	container atomic.Pointer[container]
	decider   *egress.Decider
	tunnels   func(gateway.Operation) bool // the gateway's tunnel exceptions
	broker    *credential.Broker
	// The fake secret of the fake API. It exists to show that it never leaves
	// the broker and the upstream.
	secret redact.Secret[string]

	store     *revisions.Store  // nil on a follower
	source    revisions.Source  // the store, or the client of another node's
	approvals *approval.Manager // nil on a follower
	documents map[string]*revisions.Live[*egress.Rules]
	// written fires after every write to the policy database, reports of both
	// gateways among them.
	written notifier

	pageURL, proxyAddr, endpointURL string

	stop    context.CancelFunc
	running sync.WaitGroup
	// The audit buffer delivers until everything else has stopped.
	stopDelivery context.CancelFunc
	delivering   sync.WaitGroup
	// The page's requests, which outlive the server that took them.
	pages requests
	// Close runs stoppers, waits for what runs, flushes the audit buffer, then
	// runs closers; each list in reverse.
	stoppers, closers []func()
	closing           sync.Once
	// The files with the workloads' tokens, removed by Close.
	envFiles []string
	// How many audit events Close left undelivered.
	undelivered int64
}

// Start builds a node and serves it until Close. ctx bounds only the start.
func Start(ctx context.Context, cfg Config) (*Node, error) {
	cfg.times = cfg.times.withDefaults()
	n := &Node{cfg: cfg, name: "gateway-1", log: cfg.Logger, documents: map[string]*revisions.Live[*egress.Rules]{}}
	if n.log == nil {
		n.log = slog.New(slog.DiscardHandler)
	}
	if cfg.Follow != "" {
		n.name = followerName
	}
	// Background work outlives ctx and ends with Close.
	background, stop := context.WithCancel(context.WithoutCancel(ctx))
	n.stop = stop
	if err := n.start(ctx, background); err != nil {
		n.Close() //nolint:contextcheck // it has its own bounded timeout, and ctx may have ended
		return nil, err
	}
	return n, nil
}

// start is the wiring. Its order matters: nothing is listened on before what
// decides it exists.
func (n *Node) start(ctx, background context.Context) error {
	pageListener, err := listenLoopback(ctx, n.cfg.PageAddr)
	if err != nil {
		return fmt.Errorf("page: %w", err)
	}
	n.onStop(func() { _ = pageListener.Close() })
	proxyListener, err := listenLoopback(ctx, n.cfg.ProxyAddr)
	if err != nil {
		return fmt.Errorf("proxy: %w", err)
	}
	n.onStop(func() { _ = proxyListener.Close() })
	endpointListener, err := listenLoopback(ctx, "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("endpoints: %w", err)
	}
	n.onStop(func() { _ = endpointListener.Close() })
	n.pageURL, n.proxyAddr = "http://"+pageListener.Addr().String(), proxyListener.Addr().String()
	n.endpointURL = "http://" + endpointListener.Addr().String() + "/" + endpointName

	if n.dir, err = os.MkdirTemp("", "egressgateway-"); err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	n.onClose(func() { _ = os.RemoveAll(n.dir) })
	if err := n.openAudit(ctx); err != nil {
		return err
	}
	if err := n.openIdentities(ctx); err != nil {
		return err
	}
	// The listeners of the transparent access come before the rules, which
	// name their ports.
	if err := n.openNetworks(ctx); err != nil {
		return err
	}
	if err := n.openUpstream(ctx); err != nil {
		return err
	}
	if err := n.openCredentials(); err != nil {
		return err
	}
	if err := n.openAuthority(ctx); err != nil {
		return err
	}
	if err := n.openDocuments(ctx); err != nil {
		return err
	}
	if err := n.openGateway(ctx); err != nil {
		return err
	}
	// Load once before serving. A follower that cannot reach its source yet
	// refuses everything until it can.
	for name, d := range n.documents {
		if _, err := d.Value().GetFresh(ctx, 0); err != nil {
			n.log.Warn("not loaded yet: everything is refused", "document", name, "error", err.Error())
		}
	}
	if err := n.serveEndpoints(endpointListener); err != nil {
		return err
	}
	n.serve(background, pageListener, proxyListener)
	if err := n.writeWorkloadFiles(ctx); err != nil {
		return err
	}
	if !n.cfg.Docker {
		return nil
	}
	return n.openContainer(ctx, background)
}

// openDocuments opens the policy store, or the client of another node's, and
// makes a live value of each document.
func (n *Node) openDocuments(ctx context.Context) error {
	if n.cfg.Follow == "" {
		if err := n.openStore(ctx); err != nil {
			return err
		}
	} else if err := n.openClient(); err != nil {
		return err
	}
	for name, maxAge := range map[string]time.Duration{docAccess: n.cfg.times.accessAge, docEmergency: n.cfg.times.emergencyAge} {
		opts := []revisions.LiveOption{
			revisions.WithLiveLogger(n.log),
			revisions.WithValueOptions(live.WithMaxAge(maxAge), live.WithInterval(time.Second)),
		}
		if n.store != nil {
			// The node with the documents reports for itself, so that Converged
			// covers it too. A follower's ID is the one its token stands for.
			opts = append(opts, revisions.WithFollowerID(n.name))
		}
		d, err := revisions.NewLive(n.source, name, n.compile, opts...)
		if err != nil {
			return err
		}
		n.documents[name] = d
	}
	if n.store == nil {
		return nil
	}
	// The first revisions, checked as every later one is.
	if err := n.seed(ctx, docAccess, firstAccess); err != nil {
		return fmt.Errorf("first access document: %w", err)
	}
	if err := n.seed(ctx, docEmergency, []byte(liftedEmergency)); err != nil {
		return fmt.Errorf("first emergency document: %w", err)
	}
	return nil
}

// openStore opens the policy database, and the approvals beside it.
func (n *Node) openStore(ctx context.Context) error {
	db, err := n.openDB(ctx, filepath.Join(n.dir, "app.db"), sqlitedb.WithObserver(func(t sqlitedb.TxInfo) {
		if !t.ReadOnly {
			n.written.fire()
		}
	}))
	if err != nil {
		return err
	}
	if err := revisions.Install(ctx, db); err != nil {
		return err
	}
	if err := revisions.InstallFollowers(ctx, db); err != nil {
		return err
	}
	if n.store, err = revisions.New(db); err != nil {
		return err
	}
	n.source = n.store
	return n.openApprovals(ctx, db)
}

// openClient makes the client of the node that has the documents.
func (n *Node) openClient() error {
	var transport http.RoundTripper = &bearer{token: n.cfg.FollowerToken, base: &http.Transport{Proxy: nil}}
	if n.cfg.wrapTransport != nil {
		transport = n.cfg.wrapTransport(transport)
	}
	hc := &http.Client{Transport: transport, Timeout: 15 * time.Second}
	n.onClose(hc.CloseIdleConnections)
	// A long poll: keep the wait well below the shortest maximum age, and
	// below the client's timeout.
	wait := min(n.cfg.times.emergencyAge/5, 5*time.Second)
	client, err := revisions.NewClient(n.cfg.Follow+"/revisions", hc, revisions.WithWait(wait))
	if err != nil {
		return err
	}
	n.source = client
	return nil
}

func (n *Node) openApprovals(ctx context.Context, db *sqlitedb.DB) error {
	if err := approval.Install(ctx, db); err != nil {
		return err
	}
	store, err := approval.NewSQLiteStore(db)
	if err != nil {
		return err
	}
	n.approvals, err = approval.New(store,
		func(_ context.Context, actor, group string, _ approval.Operation) (bool, error) {
			return actor == approver && group == approverGroup, nil
		},
		approval.WithRecorder(n.audit.recorder))
	return err
}

// openGateway puts the parts together.
func (n *Node) openGateway(ctx context.Context) error {
	opts := []egress.Option{}
	if n.approvals != nil {
		// A nil *approval.Manager in the interface would not be "none".
		opts = append(opts, egress.WithApprovals(n.approvals))
	}
	var err error
	n.decider, err = egress.New(n.documents[docAccess].Value(), n.documents[docEmergency].Value(), opts...)
	if err != nil {
		return err
	}
	if n.tunnels, err = egress.TunnelExceptions(n.inspection()); err != nil {
		return err
	}
	var decider gateway.Decider = n.decider
	if n.cfg.wrapDecider != nil {
		decider = n.cfg.wrapDecider(decider)
	}
	n.gateway, err = gateway.New(
		gateway.WithAuthenticator(gateway.AuthenticatorFunc(n.authenticateProxy)),
		gateway.WithConnAuthenticator(gateway.ConnAuthenticatorFunc(n.authenticateConn)),
		gateway.WithDecider(decider),
		gateway.WithCertificates(n.authority),
		gateway.WithCredentials(n.broker),
		gateway.WithAudit(n.audit.recorder),
		gateway.WithTunnelExceptions(n.tunnels),
		gateway.WithResolver(n.upstream),
		// The fake upstreams are on the IPv6 loopback address, and only
		// there: the page, the proxy and the DNS servers are on IPv4 loopback
		// addresses (listenLoopback refuses ::1), which the gateway never
		// connects to. A real gateway allows only the
		// internal addresses it has to, usually none.
		gateway.WithNetPolicy(netpolicy.Policy{
			AllowPrefixes: []netip.Prefix{netip.PrefixFrom(netip.IPv6Loopback(), 128)},
			ExtraRoots:    n.upstream.roots,
		}),
		gateway.WithLogger(n.log.With(slog.String("component", "gateway"))),
	)
	if err != nil {
		return err
	}
	n.onStop(func() {
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = n.gateway.Shutdown(shutdown) // cuts what is still open
	})
	return nil
}

// serve starts everything that runs until Close.
func (n *Node) serve(ctx context.Context, page, proxy net.Listener) {
	// Open flows are decided again when a document changes, and only then is
	// the revision reported.
	target := revisions.Target{
		Invalidate: n.gateway.Invalidate,
		Pending:    func() int { return n.gateway.Stats().Pending },
	}
	for name, d := range n.documents {
		n.runLogged(ctx, "refresh of "+name, func(ctx context.Context) error { return d.Run(ctx, target) })
	}
	delivery, stopDelivery := context.WithCancel(context.WithoutCancel(ctx))
	n.stopDelivery = stopDelivery
	n.delivering.Go(func() { n.logStopped(delivery, "audit delivery", n.audit.buffer.Run) })
	n.running.Go(func() { n.maintain(ctx) })
	n.serveNetworks(ctx)

	// The gateway must never connect to itself or to its page.
	n.gateway.Serving(proxy.Addr())
	n.gateway.Serving(page.Addr())
	// The gateway is the whole handler of the proxy server: a router in front
	// of it would rewrite proxy requests.
	n.serveHTTP(&http.Server{Handler: n.gateway, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}, proxy)
	handler := n.pageHandler()
	if n.cfg.wrapPage != nil {
		handler = n.cfg.wrapPage(handler)
	}
	n.serveHTTP(&http.Server{Handler: n.pages.track(handler), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}, page)
}

// runLogged runs a part of the node until ctx ends, and says when it stops
// before that.
func (n *Node) runLogged(ctx context.Context, what string, run func(context.Context) error) {
	n.running.Go(func() { n.logStopped(ctx, what, run) })
}

func (n *Node) logStopped(ctx context.Context, what string, run func(context.Context) error) {
	if err := run(ctx); ctx.Err() == nil {
		n.log.Error("stopped unexpectedly", "part", what, "error", fmt.Sprint(err))
	}
}

func (n *Node) serveHTTP(s *http.Server, l net.Listener) {
	n.running.Go(func() {
		if err := s.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			n.log.Error("server stopped", "address", l.Addr().String(), "error", err.Error())
		}
	})
	n.onStop(func() { _ = s.Close() })
}

// maintain renews CA issuers and retires old roots when they are due.
func (n *Node) maintain(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := n.authority.Maintain(ctx); err != nil && ctx.Err() == nil {
				n.log.Error("certificate authority maintenance", "error", err.Error())
			}
		}
	}
}

func (n *Node) openDB(ctx context.Context, path string, opts ...sqlitedb.Option) (*sqlitedb.DB, error) {
	db, err := sqlitedb.Open(ctx, path, opts...)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	n.onClose(func() { _ = db.Close() })
	return db, nil
}

// openDurableDB is for what must survive a power loss: buffered audit events
// and certificate authority state, revocations included.
func (n *Node) openDurableDB(ctx context.Context, path string) (*sqlitedb.DB, error) {
	return n.openDB(ctx, path, sqlitedb.WithSynchronous(sqlitedb.SynchronousFull))
}

func (n *Node) onStop(f func())  { n.stoppers = append(n.stoppers, f) }
func (n *Node) onClose(f func()) { n.closers = append(n.closers, f) }

// Close stops serving, waits for a limited time for the page requests that
// still run, tries for a limited time to deliver to the audit store what still
// waits, and removes the state and the files with tokens. A request that runs
// longer is left behind, and logged. What the store has not taken by then is
// deleted with the state, and logged. Calling Close again does nothing.
func (n *Node) Close() {
	n.closing.Do(func() {
		n.stop()
		for _, f := range slices.Backward(n.stoppers) {
			f()
		}
		n.running.Wait()
		// Before the flush: a second interrupt during it ends the program.
		for _, name := range n.envFiles {
			if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
				n.log.Warn("a file with a token stays", "error", err.Error())
			}
		}
		// Before the flush and the closers: a request may record and read.
		if !n.pages.wait(n.cfg.times.pages) {
			n.log.Warn("page requests are still running: they lose the state under them")
		}
		// Delivery started only if serving did.
		if n.stopDelivery != nil {
			n.stopDelivery()
			n.delivering.Wait()
			n.flush()
		}
		for _, f := range slices.Backward(n.closers) {
			f()
		}
	})
}

// flush delivers what waits in the audit buffer, for at most the drain limit.
// It runs after the gateway has stopped, so that what the shutdown itself
// records is delivered too, and after the delivery loop has ended. It stops at
// the first failed delivery.
func (n *Node) flush() {
	ctx, cancel := context.WithTimeout(context.Background(), n.cfg.times.drain)
	defer cancel()
	status, err := n.audit.buffer.Flush(ctx)
	n.undelivered = status.Pending + status.Dead
	if err == nil && n.undelivered == 0 {
		return
	}
	attrs := []any{"waiting", status.Pending, "refused", status.Dead}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	n.log.Warn("audit events not delivered: they are deleted with the state", attrs...)
}

// bearer adds the follower token to every request.
type bearer struct {
	token redact.Secret[string]
	base  http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (b *bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token.Reveal())
	return b.base.RoundTrip(r) //nolint:wrapcheck // a transport passes errors on
}

// listenLoopback refuses every address that another machine could reach, and
// ::1, where the gateway is allowed to connect to (the fake upstreams).
func listenLoopback(ctx context.Context, address string) (net.Listener, error) {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !ap.Addr().Is4() || !ap.Addr().IsLoopback() {
		return nil, fmt.Errorf("%w: %q is not an IPv4 loopback address and port", errConfig, address)
	}
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	return l, nil
}

// newSecret is a random value for one run.
func newSecret(prefix string) redact.Secret[string] {
	return redact.NewSecret(prefix + rand.Text())
}
