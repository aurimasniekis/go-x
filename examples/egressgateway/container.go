package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	_ "embed" // the script of the container
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/dns"
	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/pki/ca"
	workloads "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/docker"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// containerImage is an ordinary image with bash, curl and git. Nothing is
// installed in it or changed.
const containerImage = "buildpack-deps:bookworm-scm@sha256:f72a59dae9cb6862c944362ab93ec2d99cda8d2b8dbbabfb4b0b8a2ae832ebae"

// containerScript is what the container runs.
//
//go:embed container.sh
var containerScript string

const (
	containerTenant = "acme"
	containerName   = "container"
	// relayName is the name in the certificate that relays verify.
	relayName = "gateway.egress.internal"
	// outputLimit bounds what is shown of the container's output.
	outputLimit = 64 << 10
)

// noHostReason is why network.no_host is waived, and what to check for it.
const noHostReason = "a Docker Engine cannot show it: check that net.ipv4.conf.all.rp_filter is 1 or 2 " +
	"on the engine's host, or that nothing there listens on UDP on all addresses"

// container is the one workload that -docker starts.
type container struct {
	n      *Node
	access *access
	w      *workloads.Workload
	report isolation.Report
	// identity is what the gateway and the audit log call this start.
	identity string
	// cleanup removes what closing the workload leaves.
	cleanup func(context.Context) error

	mu      sync.Mutex // guards what follows
	closed  bool
	revoked bool   // by hand; an ended container is revoked by the Runner
	output  string // the output, kept when the container is removed
	exit    string // how the container ended
	closing sync.Mutex
}

// extraPort makes the relay of a workload accept one more port. The fake
// services listen on a high port, because an unprivileged program cannot
// listen on 443, and a workloads.Spec cannot name ports. With services on 443
// there is no need for this.
type extraPort struct {
	isolation.Platform
	port uint16
}

// Prepare implements isolation.Platform.
func (p extraPort) Prepare(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	l.Ports = append(slices.Clone(l.Ports), p.port)
	return p.Platform.Prepare(ctx, l)
}

// namePrefix begins the names of everything on the engine. It is the same at
// the next start with the same -out directory, so that Sweep finds what a
// process that was killed has left, and different for another directory.
func namePrefix(out string) string {
	sum := sha256.Sum256([]byte(out))
	return "egressgw-" + hex.EncodeToString(sum[:4])
}

// openContainer starts the container behind the gateway. It fails, and starts
// nothing, when the isolation cannot be shown.
func (n *Node) openContainer(ctx, background context.Context) error {
	// A lock per -out directory, which the name prefix comes from.
	if err := os.MkdirAll(n.cfg.Out, 0o700); err != nil {
		return fmt.Errorf("output directory: %w", err)
	}
	out, err := filepath.Abs(n.cfg.Out)
	if err != nil {
		return fmt.Errorf("output directory: %w", err)
	}
	unlock, err := lockFile(filepath.Join(out, ".lock"))
	if err != nil {
		return err
	}
	n.onClose(unlock)

	open := n.cfg.containerHost
	if open == nil {
		open = n.dockerHost
	}
	host, err := open(ctx, namePrefix(out), n.cfg.DockerGateway)
	if err != nil {
		return err
	}
	c := &container{n: n, cleanup: host.cleanup, access: &access{
		identities: n.identities, authority: n.authority, disconnect: func(id string) { n.gateway.Disconnect(id) },
		policies: map[string]bool{policyEgress: true},
	}}
	n.access = c.access
	c.access.granted = func(id string) { c.identity = id }
	gatewayAt, err := n.serveRelay(ctx, background, c.access, host.address)
	if err != nil {
		return err
	}
	platform, err := host.platform(gatewayAt)
	if err != nil {
		return err
	}
	// The fake services of build-agent's port answer every host name.
	port := n.workloads[0].network.tlsPort
	runner, err := workloads.New(extraPort{platform, port}, host.binaries, c.access,
		// The one waiver. Everything else has to be shown.
		workloads.WithProfile(isolation.Profile{Waive: map[isolation.Guarantee]string{isolation.NoHost: noHostReason}}),
		workloads.WithLogger(n.log.With(slog.String("component", "workload"))),
	)
	if err != nil {
		return fmt.Errorf("runner: %w", err)
	}
	// What a process with this prefix left, if one was killed. Its grants died
	// with its identity store, which is in memory. An application that keeps
	// identities in a database revokes them here first; see the guide.
	removed, err := runner.Sweep(ctx, func(string, int64) bool { return false })
	if err != nil {
		return fmt.Errorf("remove leftovers: %w", err)
	}
	if removed > 0 {
		n.log.Warn("removed what an earlier process left on the engine", "workloads", removed)
	}
	// From here on, whatever happens, the engine is left as it was.
	n.onStop(func() { //nolint:contextcheck // it has its own bounded time, and ctx has ended by then
		closing, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := c.close(closing); err != nil {
			n.log.Error("the container or something of it may be left: the next start removes it", "error", err.Error())
		}
		if c.cleanup != nil {
			if err := c.cleanup(closing); err != nil {
				n.log.Warn("the helper image is left on the engine", "error", err.Error())
			}
		}
	})

	spec := workloads.Spec{
		ID: containerName, Tenant: containerTenant, Image: cmp.Or(n.cfg.image, containerImage),
		Command: []string{"bash", "-c", containerScript},
		Env:     map[string]string{"PORT": strconv.Itoa(int(port)), "HOME": "/tmp"},
		WorkDir: "/tmp", User: "65534",
		Gateway:  workloads.Gateway{NoProxy: true}, // transparent access only
		Policies: []string{policyEgress},
	}
	n.log.Info("checking the isolation and starting the container; the first run pulls the image", "image", spec.Image)
	report, err := runner.Validate(ctx, spec)
	c.report = report
	n.logReport(report)
	if err != nil {
		return notStarted(err)
	}
	if c.w, err = runner.Start(ctx, spec); err != nil {
		return notStarted(err)
	}
	c.access.granted = nil
	c.report = c.w.Report()
	n.container.Store(c)
	n.running.Go(func() { c.wait(background) })
	return nil
}

// notStarted says why a container does not run.
func notStarted(err error) error {
	var refused *isolation.RefusedError
	if !errors.As(err, &refused) {
		return fmt.Errorf("the container was not started: %w", err)
	}
	var why strings.Builder
	for _, p := range refused.Problems {
		fmt.Fprintf(&why, "\n  %s: %s (%s)", cmp.Or(string(p.Guarantee), "the engine"), p.Reason, p.Remedy)
	}
	return fmt.Errorf("the container was not started, the isolation it needs cannot be shown:%s\n%w", why.String(), err)
}

// logReport prints the preflight report: what is enforced, what is not, and
// what is waived and why.
func (n *Node) logReport(r isolation.Report) {
	for _, f := range r.Findings {
		n.log.Info("preflight", "guarantee", f.Guarantee, "level", f.Level, "detail", f.Detail)
	}
	for _, w := range r.Waivers {
		n.log.Warn("preflight: waived", "guarantee", w.Guarantee, "why", w.Reason)
	}
}

// serveRelay serves the gateway's side of the relays, which run beside the
// containers: TCP goes to the transparent entry of the gateway, DNS to a DNS
// server, and every stream carries the token of its container. The listener is
// on an address that containers reach, so others may reach it too: it speaks
// TLS 1.3 only and refuses a stream without a working token.
func (n *Node) serveRelay(ctx, background context.Context, a *access, address netip.Addr) (docker.Gateway, error) {
	var none docker.Gateway
	// An authority of its own, which no workload is told to trust.
	authority, err := ca.New(ca.NewMemory(), plainSealer{})
	if err != nil {
		return none, fmt.Errorf("relay authority: %w", err)
	}
	if _, err := authority.Create(ctx, "relay", ca.Spec{}); err != nil {
		return none, fmt.Errorf("relay authority: %w", err)
	}
	roots, _, err := authority.Roots(ctx, "relay")
	if err != nil {
		return none, fmt.Errorf("relay authority: %w", err)
	}
	var rootsPEM []byte
	for _, r := range roots {
		rootsPEM = append(rootsPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: r.Raw})...)
	}
	var lc net.ListenConfig
	raw, err := lc.Listen(ctx, "tcp4", netip.AddrPortFrom(address, 0).String())
	if err != nil {
		return none, fmt.Errorf("listen for relays: %w", err)
	}
	at, err := netip.ParseAddrPort(raw.Addr().String())
	if err != nil {
		_ = raw.Close()
		return none, fmt.Errorf("listen for relays: %w", err)
	}
	relays, err := relay.NewListener(raw, &tls.Config{
		MinVersion: tls.VersionTLS13,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) { //nolint:contextcheck // the handshake's context
			return authority.Issue(hello.Context(), ca.LeafRequest{Domain: "relay", DNSNames: []string{relayName}})
		},
	}, relay.WithAuthorizer(a.authorize))
	if err != nil {
		_ = raw.Close()
		return none, fmt.Errorf("relay listener: %w", err)
	}
	n.log.Info("relay listener: containers connect here, and so can others on this network", "address", at.String())
	streams := &dnsStreams{Listener: relays.Service(relay.DNS)}
	names, err := dns.NewServer(dns.Arrival(func(ctx context.Context, q dns.Query) (bool, error) {
		id, err := a.identity(ctx, streams.token(q.Remote))
		if err != nil {
			return false, err
		}
		return n.resolves(ctx, id, q.Name)
	}))
	if err != nil {
		_ = raw.Close()
		return none, fmt.Errorf("dns server: %w", err)
	}
	n.gateway.Serving(raw.Addr())
	n.runLogged(background, "dns of the relays", func(ctx context.Context) error { return names.Serve(ctx, streams) })
	n.runLogged(background, "transparent entry of the relays", func(ctx context.Context) error {
		// 443 is TLS and 80 is HTTP; the port of the fake services is TLS too.
		return n.gateway.ServeTransparent(ctx, relays.Service(relay.TCP), gateway.Transparent{
			Services: map[uint16]gateway.Service{
				443: gateway.ServiceTLS, 80: gateway.ServiceHTTP, n.workloads[0].network.tlsPort: gateway.ServiceTLS,
			},
		})
	})
	n.runLogged(background, "relay listener", relays.Serve)
	return docker.Gateway{Address: at, ServerName: relayName, RootsPEM: rootsPEM}, nil
}

// dnsStreams remembers which token each open DNS stream came with, because a
// DNS query says only which connection it is from.
type dnsStreams struct {
	net.Listener
	tokens sync.Map // netip.AddrPort of the other end to *string
}

// Accept implements net.Listener.
func (s *dnsStreams) Accept() (net.Conn, error) {
	c, err := s.Listener.Accept()
	if err != nil {
		return nil, err //nolint:wrapcheck // a listener's errors go through as they are
	}
	stream, ok := c.(*relay.Conn)
	if !ok {
		_ = c.Close()
		return nil, errUnknownWorkload
	}
	from, err := netip.ParseAddrPort(c.RemoteAddr().String())
	token := stream.Token()
	if err == nil {
		s.tokens.Store(from, &token)
	}
	// Only its own entry: a late Close must not remove the entry of a newer
	// stream from the same address and port.
	return &dnsStream{Conn: c, forget: func() { s.tokens.CompareAndDelete(from, &token) }}, nil
}

// token returns "", which no lease has, for a stream it does not know.
func (s *dnsStreams) token(from netip.AddrPort) string {
	t, _ := s.tokens.Load(from)
	if token, ok := t.(*string); ok {
		return *token
	}
	return ""
}

type dnsStream struct {
	net.Conn
	forget func()
}

// Close implements net.Conn.
func (c *dnsStream) Close() error {
	c.forget()
	return c.Conn.Close() //nolint:wrapcheck // a connection's errors go through as they are
}

// wait records how the container ended. The Runner revokes its grant then.
func (c *container) wait(ctx context.Context) {
	code, err := c.w.Wait(ctx)
	if ctx.Err() != nil {
		return
	}
	how := "exited with code " + strconv.Itoa(code)
	switch {
	case errors.Is(err, isolation.ErrBroken):
		// The Runner revokes on its own; this shares its attempt.
		how = "broken: isolation lost, access revoked"
		if c.w.Revoke(ctx) != nil {
			how = "broken: isolation lost, access NOT revoked"
		}
		if errors.Is(err, isolation.ErrStopUnconfirmed) {
			how += "; the container may still run"
		}
	case err != nil:
		how = "cannot be watched: " + err.Error()
	}
	c.n.log.Info("the container " + how)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.exit = how
}

// logs returns what the container has written so far.
func (c *container) logs(ctx context.Context) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return c.output
	}
	var b strings.Builder
	if err := c.w.Logs(ctx, &b, &b); err != nil {
		fmt.Fprintf(&b, "\n(the output cannot be read: %s)\n", err)
	}
	return b.String()
}

// revoke ends the grant and cuts the open connections; the container stays.
func (c *container) revoke(ctx context.Context) error {
	if err := c.w.Revoke(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.revoked = true
	return nil
}

// close revokes the grant and removes the container and everything around it.
// Calling it again tries again what failed.
func (c *container) close(ctx context.Context) error {
	if c.w == nil {
		return nil // it was never started, and Start removed what it made
	}
	c.closing.Lock()
	defer c.closing.Unlock()
	output := c.logs(ctx)
	if err := c.w.Close(ctx); err != nil {
		return fmt.Errorf("close the container: %w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed, c.output = true, output
	}
	return nil
}
