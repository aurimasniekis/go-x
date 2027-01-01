package main

import (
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
	"strconv"
	"sync"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/aurimasniekis/go-x/approval/core"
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
	decider    *egress.Decider
	broker     *credential.Broker
	// The fake secret of the fake API. It exists to show that it never leaves
	// the broker and the upstream.
	secret redact.Secret[string]

	store     *revisions.Store  // nil on a follower
	client    *revisions.Client // nil on the node that has the documents
	approvals *approval.Manager // nil on a follower
	documents map[string]*document

	applied  notifier // a document was applied
	reported notifier // a report was made

	pageURL, proxyAddr string

	stop    context.CancelFunc
	running sync.WaitGroup
	// Close runs stoppers, waits for what runs, then runs closers, each list
	// in reverse.
	stoppers, closers []func()
}

// Start builds a node and serves it until Close. ctx bounds only the start.
func Start(ctx context.Context, cfg Config) (*Node, error) {
	n := &Node{cfg: cfg, name: "gateway-1", log: cfg.Logger, documents: map[string]*document{}}
	if n.log == nil {
		n.log = slog.New(slog.DiscardHandler)
	}
	if cfg.Follow != "" {
		n.name = "gateway-2"
	}
	// Background work outlives ctx and ends with Close.
	background, stop := context.WithCancel(context.WithoutCancel(ctx))
	n.stop = stop
	if err := n.start(ctx, background); err != nil {
		n.Close()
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
	n.pageURL, n.proxyAddr = "http://"+pageListener.Addr().String(), proxyListener.Addr().String()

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
	for _, d := range n.documents {
		if _, err := d.value.GetFresh(ctx, 0); err != nil {
			n.log.Warn("not loaded yet: everything is refused", "document", d.name, "error", err.Error())
		}
	}
	n.serve(background, pageListener, proxyListener)
	return n.writeWorkloadFiles(ctx)
}

// openDocuments opens the policy store, or the client of another node's, and
// makes a live value of each document.
func (n *Node) openDocuments(ctx context.Context) error {
	loaders := map[string]fetch{}
	if n.cfg.Follow == "" {
		db, err := n.openDB(ctx, filepath.Join(n.dir, "app.db"))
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
		if err := n.openApprovals(ctx, db); err != nil {
			return err
		}
		for _, name := range []string{docAccess, docEmergency} {
			loaders[name] = func(ctx context.Context, have revisions.Head) (revisions.Revision, revisions.Head, error) {
				return n.store.Load(ctx, name, have)
			}
		}
		if err := n.seed(ctx, docAccess, firstAccess); err != nil {
			return fmt.Errorf("first access document: %w", err)
		}
		if err := n.seed(ctx, docEmergency, []byte{}); err != nil {
			return fmt.Errorf("first emergency document: %w", err)
		}
	} else {
		hc := &http.Client{
			Transport: &bearer{token: n.cfg.FollowerToken, base: &http.Transport{Proxy: nil}},
			Timeout:   15 * time.Second,
		}
		n.onClose(hc.CloseIdleConnections)
		// A long poll: keep the wait well below the shortest maximum age.
		client, err := revisions.NewClient(n.cfg.Follow+"/revisions", hc, revisions.WithWait(3*time.Second))
		if err != nil {
			return err
		}
		n.client = client
		for _, name := range []string{docAccess, docEmergency} {
			loaders[name] = client.Loader(name)
		}
	}
	// The emergency document gets the shorter maximum age: a node that cannot
	// confirm it stops sooner.
	for name, maxAge := range map[string]time.Duration{docAccess: 30 * time.Second, docEmergency: 15 * time.Second} {
		d, err := n.newDocument(name, loaders[name], maxAge)
		if err != nil {
			return err
		}
		n.documents[name] = d
	}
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
	n.decider, err = egress.New(n.documents[docAccess].value, n.documents[docEmergency].value, opts...)
	if err != nil {
		return err
	}
	excepted := n.exceptions()
	entries := make([]string, len(excepted))
	for i, e := range excepted {
		entries[i] = net.JoinHostPort(e.Host, strconv.Itoa(int(e.Port)))
	}
	tunnels, err := gateway.HostList(entries...)
	if err != nil {
		return err
	}
	n.gateway, err = gateway.New(
		gateway.WithAuthenticator(gateway.AuthenticatorFunc(n.authenticateProxy)),
		gateway.WithConnAuthenticator(gateway.ConnAuthenticatorFunc(n.authenticateConn)),
		gateway.WithDecider(n.decider),
		gateway.WithCertificates(n.authority),
		gateway.WithCredentials(n.broker),
		gateway.WithAudit(n.audit.recorder),
		gateway.WithTunnelExceptions(tunnels),
		gateway.WithResolver(n.upstream),
		// The fake upstreams are on the IPv6 loopback address, and only
		// there: the page, the proxy and the DNS servers are on 127.0.0.1,
		// which the gateway never connects to. A real gateway allows only the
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
	// Open flows are decided again when a document changes.
	for _, d := range n.documents {
		d.value.OnChange(func(s live.Snapshot[*egress.Rules]) { n.changed(d, s) })
	}
	return nil
}

// serve starts everything that runs until Close.
func (n *Node) serve(ctx context.Context, page, proxy net.Listener) {
	for _, d := range n.documents {
		n.running.Go(func() { _ = d.value.Run(ctx) })
	}
	n.running.Go(func() { _ = n.audit.buffer.Run(ctx) })
	n.running.Go(func() { n.report(ctx) })
	n.running.Go(func() { n.maintain(ctx) })
	n.serveNetworks(ctx)

	// The gateway must never connect to itself or to its page.
	n.gateway.Serving(proxy.Addr())
	n.gateway.Serving(page.Addr())
	// The gateway is the whole handler of the proxy server: a router in front
	// of it would rewrite proxy requests.
	n.serveHTTP(&http.Server{Handler: n.gateway, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}, proxy)
	n.serveHTTP(&http.Server{Handler: n.pageHandler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}, page)
}

func (n *Node) serveHTTP(s *http.Server, l net.Listener) {
	n.running.Go(func() {
		if err := s.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			n.log.Error("server stopped", "address", l.Addr().String(), "error", err.Error())
		}
	})
	n.onStop(func() { _ = s.Close() })
}

// report tells the node with the documents what this one serves, and that node
// records it for itself, so that Converged covers both.
func (n *Node) report(ctx context.Context) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		applied := n.applied.wait()
		for _, d := range n.documents {
			h := d.appliedHead()
			f := revisions.Follower{
				Name: d.name, Sequence: h.Sequence, Digest: h.Digest,
				// Open flows not yet decided again still run under the old
				// rules.
				Pending: n.gateway.Stats().Pending,
				MaxAge:  d.maxAge,
			}
			if err := d.value.Status().LastError; err != nil {
				f.Error = "the newest revision is not loaded" // no detail: it may name addresses
			}
			var err error
			if n.store != nil {
				f.ID = n.name
				err = n.store.Report(ctx, f)
			} else {
				err = n.client.Report(ctx, f)
			}
			if err != nil && ctx.Err() == nil {
				n.log.Warn("report failed", "document", d.name, "error", err.Error())
			}
		}
		n.reported.fire()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-applied:
		}
	}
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

// Close stops serving and removes the state. It may be called once.
func (n *Node) Close() {
	n.stop()
	for _, f := range slices.Backward(n.stoppers) {
		f()
	}
	n.running.Wait()
	for _, f := range slices.Backward(n.closers) {
		f()
	}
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

// listenLoopback refuses every address that another machine could reach.
func listenLoopback(ctx context.Context, address string) (net.Listener, error) {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !ap.Addr().IsLoopback() {
		return nil, fmt.Errorf("%w: %q is not a loopback address and port", errConfig, address)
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
