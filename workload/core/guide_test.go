package workload_test

// The code of the guides, as it is there: TestGuideCode compares them, and
// TestGuideAccess runs it.

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
	"github.com/aurimasniekis/go-x/pki/trust"
	workload "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/identity"
)

// Access registers a workload with the identity store and the CA, and answers
// the gateway about it.
type Access struct {
	Identity *identity.Manager
	CA       *ca.Manager
	Gateway  *gateway.Gateway
	Policies map[string]bool // the names that exist
	ProxyURL string          // such as "http://proxy.gateway.internal:3128"
}

// newIdentities is the identity store. Whatever revokes a lease through it,
// also an administrator's page, cuts what the gateway has open for the lease.
func (a *Access) newIdentities(enrollments, leases token.Store[identity.Claims]) (*identity.Manager, error) {
	return identity.New(enrollments, leases, identity.WithOnRevoke(a.cut))
}

func (a *Access) cut(_ context.Context, r identity.Revocation) {
	for _, leaseID := range r.LeaseIDs {
		a.disconnect(r.Tenant, r.WorkloadID, leaseID)
	}
}

func (a *Access) disconnect(tenant, workloadID, leaseID string) {
	// A process that only cleans up after a crash may have no gateway.
	if a.Gateway != nil {
		a.Gateway.Disconnect(identityID(tenant, workloadID, leaseID))
	}
}

// identityID is the gateway identity of a lease: one for each lease, and
// readable in audit entries. It is the string form of identity.Name, which keeps
// two workloads from reading the same, and identity.ParseName reads it back.
func identityID(tenant, workloadID, leaseID string) string {
	return identity.Name{Tenant: tenant, WorkloadID: workloadID, LeaseID: leaseID}.String()
}

// purpose is the attribute that marks the leases Grant makes. Nothing else that
// writes to the same store may set it.
const purpose, purposeRelay = "purpose", "relay"

func (a *Access) Grant(ctx context.Context, start workload.Start) (_ workload.Grant, err error) {
	s := start.Spec
	// Refuse what is not understood, before anything is granted.
	for _, name := range s.Policies {
		if !a.Policies[name] {
			return workload.Grant{}, fmt.Errorf("%w: %q", workload.ErrUnknownPolicy, name)
		}
	}
	if s.Gateway.TLS != workload.TLSRequired {
		return workload.Grant{}, errors.New("this gateway inspects every connection")
	}
	// The trust domain of the CA is the tenant, and "default" for no tenant:
	// what pki/ca makes of it for the gateway unless told otherwise.
	domain := s.Tenant
	if domain == "" {
		domain = "default"
	}
	certificates, _, err := a.CA.Roots(ctx, domain)
	if err != nil {
		return workload.Grant{}, err
	}
	roots, err := trust.New(certificates...)
	if err != nil {
		return workload.Grant{}, err
	}

	attributes := maps.Clone(s.Labels)
	if attributes == nil {
		attributes = map[string]string{}
	}
	attributes[purpose] = purposeRelay // after the labels, which cannot set it
	attributes["image"] = s.Image
	attributes["policies"] = strings.Join(s.Policies, ",")
	attributes["generation"] = strconv.FormatInt(start.Generation, 10)
	enrollment, _, err := a.Identity.CreateEnrollment(ctx, identity.EnrollmentInput{
		Claims: identity.Claims{WorkloadID: s.ID, Tenant: s.Tenant, Attributes: attributes},
	})
	if err != nil {
		return workload.Grant{}, err
	}
	// The relay presents its token for every connection, and an enrollment
	// token works once: enroll here, and hand out the lease.
	token, lease, err := a.Identity.Enroll(ctx, enrollment, netip.Addr{})
	if err != nil {
		return workload.Grant{}, err
	}
	return workload.Grant{
		Token:    token,
		Roots:    roots,
		ProxyURL: a.ProxyURL,
		Expires:  lease.ExpiresAt,
		Renew: func(ctx context.Context) (string, time.Time, error) {
			// Checks and extends in one atomic step of the store.
			renewed, err := a.Identity.Renew(ctx, token, netip.Addr{})
			if err != nil {
				return "", time.Time{}, err
			}
			return token, renewed.ExpiresAt, nil
		},
		Revoke: func(ctx context.Context) error {
			// This lease, not every lease of the ID: a newer start of the
			// same workload keeps its own.
			return a.revoke(ctx, s.Tenant, s.ID, lease.ID)
		},
	}, nil
}

// revoke ends one lease.
func (a *Access) revoke(ctx context.Context, tenant, id, leaseID string) error {
	err := a.Identity.RevokeLease(ctx, tenant, leaseID)
	// The hook has cut what is open, unless the store could not look the
	// lease up: cut it all the same.
	a.disconnect(tenant, id, leaseID)
	// An expired lease that was purged is gone: that is revoked.
	if errors.Is(err, identity.ErrNotFound) {
		return nil
	}
	return err
}

// RevokeStart ends what one start of a workload was granted, for a process
// that no longer has its Grant.
func (a *Access) RevokeStart(ctx context.Context, tenant, id string, generation int64) error {
	leases, err := a.Identity.List(ctx, tenant, id)
	if err != nil {
		return err
	}
	for _, lease := range leases {
		if lease.Claims.Attributes["generation"] == strconv.FormatInt(generation, 10) {
			err = errors.Join(err, a.revoke(ctx, tenant, id, lease.ID))
		}
	}
	return err
}

type connKey struct{}

// identity is who holds a token. Every entry asks it.
func (a *Access) identity(ctx context.Context, token string) (gateway.Identity, error) {
	lease, err := a.Identity.Authenticate(ctx, token, netip.Addr{})
	if err != nil {
		return gateway.Identity{}, err
	}
	if lease.Claims.Attributes[purpose] != purposeRelay {
		return gateway.Identity{}, errors.New("not a lease for a relay")
	}
	return gateway.Identity{
		ID:     identityID(lease.Claims.Tenant, lease.Claims.WorkloadID, lease.ID),
		Tenant: lease.Claims.Tenant, Attributes: lease.Claims.Attributes, ExpiresAt: lease.ExpiresAt,
	}, nil
}

// authorize is the relay listener's answer to "may this stream in at all?".
// It is asked for every service, also DNS.
func (a *Access) authorize(ctx context.Context, token string, _ relay.Service, _ netip.AddrPort) error {
	_, err := a.identity(ctx, token)
	return err
}

// identify is the gateway's answer to "whose connection is this?".
func (a *Access) identify(ctx context.Context, c net.Conn) (gateway.Identity, error) {
	stream, ok := c.(*relay.Conn)
	if !ok {
		return gateway.Identity{}, errors.New("not a relayed connection")
	}
	return a.identity(ctx, stream.Token())
}

// options are what the gateway is built with, for transparent connections and
// for the explicit proxy.
func (a *Access) options() []gateway.Option {
	return []gateway.Option{
		gateway.WithConnAuthenticator(gateway.ConnAuthenticatorFunc(a.identify)),
		gateway.WithAuthenticator(gateway.AuthenticatorFunc(
			func(ctx context.Context, _ *http.Request) (gateway.Identity, error) {
				c, ok := ctx.Value(connKey{}).(net.Conn)
				if !ok {
					return gateway.Identity{}, errors.New("no connection")
				}
				return a.identify(ctx, c)
			})),
	}
}

// proxyServer serves the explicit proxy on the relayed connections of the
// proxy's port.
func proxyServer(g *gateway.Gateway) *http.Server {
	return &http.Server{
		Handler:           g,
		ReadHeaderTimeout: 10 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, connKey{}, c)
		},
	}
}

// byPort is the listener of one server: the relayed connections of some ports.
type byPort struct {
	net.Listener // the TCP service of the relay listener, for its address
	conns        chan net.Conn
	closed       chan struct{}
	once         *sync.Once
}

func (l byPort) Accept() (net.Conn, error) {
	select {
	case c, ok := <-l.conns:
		if ok {
			return c, nil
		}
	case <-l.closed:
	}
	return nil, net.ErrClosed
}

// Close closes this half only.
func (l byPort) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

// split gives the connections of proxyPort to the proxy and the rest to the
// transparent entry. The port is the one the workload connected to.
func split(tcp net.Listener, proxyPort uint16) (proxy, transparent byPort) {
	half := func() byPort { return byPort{tcp, make(chan net.Conn), make(chan struct{}), new(sync.Once)} }
	proxy, transparent = half(), half()
	go func() {
		defer close(proxy.conns)
		defer close(transparent.conns)
		for {
			c, err := tcp.Accept()
			if err != nil {
				return
			}
			to := transparent
			if a, err := netip.ParseAddrPort(c.LocalAddr().String()); err == nil && a.Port() == proxyPort {
				to = proxy
			}
			select {
			case to.conns <- c:
			case <-to.closed: // its server has stopped
				_ = c.Close()
			}
		}
	}()
	return proxy, transparent
}

// dnsService is a DNS server, such as the one of network/dns.
type dnsService interface {
	Serve(ctx context.Context, l net.Listener) error
}

// dnsTokens remembers the token of each open DNS stream, because a DNS query
// says only which address it came from.
type dnsTokens struct {
	net.Listener          // the DNS service of the relay listener
	open         sync.Map // netip.AddrPort of the other end to *dnsStream
}

type dnsStream struct {
	net.Conn
	token string
	from  netip.AddrPort
	in    *dnsTokens
}

func (d *dnsTokens) Accept() (net.Conn, error) {
	c, err := d.Listener.Accept()
	if err != nil {
		return nil, err
	}
	stream, relayed := c.(interface{ Token() string }) // a *relay.Conn
	if from, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil && relayed {
		// Unmapped, as dns.Query.Remote is.
		s := &dnsStream{c, stream.Token(), netip.AddrPortFrom(from.Addr().Unmap(), from.Port()), d}
		d.open.Store(s.from, s)
		return s, nil
	}
	return c, nil // not remembered, so its queries have no token
}

// token is "", which no lease has, for an address that has no stream.
func (d *dnsTokens) token(from netip.AddrPort) string {
	v, _ := d.open.Load(from)
	if s, ok := v.(*dnsStream); ok {
		return s.token
	}
	return ""
}

func (s *dnsStream) Close() error {
	// Its own entry only: a newer stream may have the address by now.
	s.in.open.CompareAndDelete(s.from, s)
	return s.Conn.Close()
}

func serve(ctx context.Context, access *Access, tcpListener net.Listener, tlsConfig *tls.Config,
	decider gateway.Decider, dnsServer dnsService, names *dnsTokens, errs chan<- error,
) error {
	relays, err := relay.NewListener(tcpListener, tlsConfig, relay.WithAuthorizer(access.authorize))
	if err != nil {
		return err
	}
	g, err := gateway.New(append(access.options(), gateway.WithDecider(decider), gateway.WithCertificates(access.CA))...)
	if err != nil {
		return err
	}
	access.Gateway = g

	proxy, transparent := split(relays.Service(relay.TCP), 3128)
	go func() { errs <- proxyServer(g).Serve(proxy) }()
	go func() { errs <- g.ServeTransparent(ctx, transparent, gateway.Transparent{}) }()
	names.Listener = relays.Service(relay.DNS)
	go func() { errs <- dnsServer.Serve(ctx, names) }()
	go func() { errs <- relays.Serve(ctx) }()
	return nil
}

// leftovers is the part of the application that remembers what it started.
type leftovers interface {
	Lookup(id string, generation int64) (tenant string, wanted bool)
}

func sweep(ctx context.Context, runner *workload.Runner, access *Access, store leftovers, log *slog.Logger) (int, error) {
	removed, err := runner.Sweep(ctx, func(id string, generation int64) bool {
		tenant, wanted := store.Lookup(id, generation) // what your Access was told
		if wanted {
			return true
		}
		if err := access.RevokeStart(ctx, tenant, id, generation); err != nil {
			log.Error("a leftover workload was not revoked", "workload", id, "generation", generation, "error", err)
			return true // keep it, so that the next Sweep tries again
		}
		return false
	})
	return removed, err
}

// Everything below tests the code above.

func TestGuideCode(t *testing.T) {
	t.Parallel()
	// One space for any run of them: the guides indent with spaces.
	flat := func(s string) string {
		var out strings.Builder
		for line := range strings.Lines(s) {
			out.WriteString(strings.Join(strings.Fields(line), " "))
			out.WriteByte('\n')
		}
		return out.String()
	}
	source, err := os.ReadFile("guide_test.go")
	if err != nil {
		t.Fatal(err)
	}
	have := flat(string(source))
	for _, guide := range []struct{ file, from string }{
		{"docs/access.md", "## Writing it"},
		{"docs/running.md", "## After a crash"},
	} {
		text, err := os.ReadFile(guide.file)
		if err != nil {
			t.Fatal(err)
		}
		_, part, ok := strings.Cut(string(text), guide.from)
		if !ok {
			t.Fatalf("%s: no %q", guide.file, guide.from)
		}
		if guide.file == "docs/running.md" {
			part, _, _ = strings.Cut(part, "\n## ")
		}
		blocks := strings.Split(part, "\n```")
		found := 0
		for i := 1; i < len(blocks); i += 2 {
			code, ok := strings.CutPrefix(blocks[i], "go\n")
			if !ok {
				continue
			}
			found++
			// Imports are compared line by line, without the brackets.
			if imports, ok := strings.CutPrefix(code, "import ("); ok {
				for line := range strings.Lines(flat(strings.TrimSuffix(imports, ")"))) {
					if !strings.Contains(have, line) {
						t.Errorf("%s imports what the test does not: %s", guide.file, line)
					}
				}
				continue
			}
			if !strings.Contains(have, flat(code+"\n")) {
				t.Errorf("%s: this is not the code that is tested:\n%s", guide.file, code)
			}
		}
		if found == 0 {
			t.Errorf("%s: no code", guide.file)
		}
	}
}

// echoDNS stands in for the DNS server: it answers two bytes with the same, if
// the handler of the guide would find an identity for the asker.
type echoDNS struct {
	access *Access
	names  *dnsTokens
}

func (e echoDNS) Serve(ctx context.Context, l net.Listener) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		c, err := l.Accept()
		if err != nil {
			return ctx.Err()
		}
		wg.Go(func() {
			defer func() { _ = c.Close() }()
			b := make([]byte, 2)
			for {
				if _, err := io.ReadFull(c, b); err != nil {
					return
				}
				from, err := netip.ParseAddrPort(c.RemoteAddr().String())
				if err != nil {
					return
				}
				from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
				if _, err := e.access.identity(ctx, e.names.token(from)); err != nil {
					b = []byte("no")
				}
				if _, err := c.Write(b); err != nil {
					return
				}
			}
		})
	}
}

// relayed is the test's relay.
type relayed struct {
	address string
	tls     *tls.Config
}

// stream opens one stream as a relay does, and reports whether the listener
// took it. first is what the workload sends.
func (r relayed) stream(t *testing.T, token string, service relay.Service, port uint16, first string) (net.Conn, bool) {
	t.Helper()
	c, err := (&tls.Dialer{Config: r.tls}).DialContext(t.Context(), "tcp", r.address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	message := frameOf(token, service, port)
	if _, err := c.Write(append(message, first...)); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 1)
	if _, err := io.ReadFull(c, reply); err != nil || reply[0] != 1 {
		return c, false
	}
	return c, true
}

// frameOf is what a relay sends before the bytes of a stream: length, version,
// service, address length, address, port and token.
func frameOf(token string, service relay.Service, port uint16) []byte {
	frame := []byte{1, byte(service), 4, 192, 0, 2, 1}
	frame = binary.BigEndian.AppendUint16(frame, port)
	frame = append(frame, token...)
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(frame))), frame...)
}

// framed is a stream of a relay as something to speak TLS over.
type framed struct {
	net.Conn
	token          string
	port           uint16
	sent, answered bool
}

func (f *framed) Write(b []byte) (int, error) {
	if !f.sent {
		f.sent = true
		if _, err := f.Conn.Write(frameOf(f.token, relay.TCP, f.port)); err != nil {
			return 0, err
		}
	}
	return f.Conn.Write(b)
}

func (f *framed) Read(b []byte) (int, error) {
	if !f.answered {
		reply := make([]byte, 1)
		if _, err := io.ReadFull(f.Conn, reply); err != nil {
			return 0, err
		}
		if reply[0] != 1 {
			return 0, errors.New("refused")
		}
		f.answered = true
	}
	return f.Conn.Read(b)
}

func status(t *testing.T, c net.Conn) int {
	t.Helper()
	response, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	return response.StatusCode
}

type known map[string]bool

func (k known) Lookup(id string, _ int64) (string, bool) { return "", k[id] }

// guide is the Access of the guide behind its gateway, serving.
type guide struct {
	access *Access
	leases *identity.Manager
	relay  relayed
	roots  *x509.CertPool

	mu      sync.Mutex
	decided []map[string]string
}

// serveGuide puts the guide's code together with the released identity store,
// CA, gateway and relay listener.
func serveGuide(t *testing.T) *guide {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	authority, err := ca.New(ca.NewMemory(), catest.NewSealer())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authority.Create(ctx, "default", ca.Spec{}); err != nil {
		t.Fatal(err)
	}
	access := &Access{CA: authority, Policies: map[string]bool{"registry": true}}
	access.Identity, err = access.newIdentities(
		token.NewMemoryStore[identity.Claims](), token.NewMemoryStore[identity.Claims]())
	if err != nil {
		t.Fatal(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := authority.Certificate(ctx, "", "relay.test")
	if err != nil {
		t.Fatal(err)
	}
	roots, _, err := authority.Roots(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	for _, root := range roots {
		pool.AddCert(root)
	}
	g := &guide{access: access, leases: access.Identity, roots: pool, relay: relayed{
		listener.Addr().String(), &tls.Config{RootCAs: pool, ServerName: "relay.test", MinVersion: tls.VersionTLS13},
	}}
	decider := gateway.DeciderFunc(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if op.Method == "" { // a connection, such as the TLS one that is inspected
			return gateway.Verdict{Allow: true}, nil
		}
		g.decided = append(g.decided, op.Identity.Attributes)
		return gateway.Verdict{Reason: "the test denies every request"}, nil
	})
	names := &dnsTokens{}
	errs := make(chan error, 4)
	err = serve(ctx, access, listener, &tls.Config{Certificates: []tls.Certificate{*certificate}},
		decider, echoDNS{access, names}, names, errs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		for range 4 {
			t.Log(<-errs)
		}
	})
	return g
}

func (g *guide) grant(t *testing.T, id string, generation int64) workload.Grant {
	t.Helper()
	granted, err := g.access.Grant(t.Context(), workload.Start{
		Spec: workload.Spec{
			ID: id, Image: "image", Policies: []string{"registry"},
			Labels:  map[string]string{purpose: "a label does not set it"},
			Gateway: workload.Gateway{TLS: workload.TLSRequired},
		},
		Generation: generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	return granted
}

// transparent opens a TLS connection that the gateway inspects.
func (g *guide) transparent(t *testing.T, token string) *tls.Conn {
	t.Helper()
	c, err := (&tls.Dialer{Config: g.relay.tls}).DialContext(t.Context(), "tcp", g.relay.address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return tls.Client(&framed{Conn: c, token: token, port: 443},
		&tls.Config{RootCAs: g.roots, ServerName: "example.test", MinVersion: tls.VersionTLS12})
}

// denied makes one request on an open connection and expects the decider's no.
func denied(t *testing.T, c net.Conn, r *bufio.Reader) {
	t.Helper()
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d", response.StatusCode)
	}
}

// A revocation that does not go through the Grant cuts the open streams of its
// leases, and no others.
func TestGuideRevokeOutsideGrant(t *testing.T) {
	t.Parallel()
	for name, revoke := range map[string]func(context.Context, *identity.Manager, identity.Lease) error{
		"RevokeLease": func(ctx context.Context, m *identity.Manager, l identity.Lease) error {
			return m.RevokeLease(ctx, l.Claims.Tenant, l.ID)
		},
		"Revoke": func(ctx context.Context, m *identity.Manager, l identity.Lease) error {
			_, err := m.Revoke(ctx, l.Claims.Tenant, l.Claims.WorkloadID)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := serveGuide(t)
			open := func(id string) (*tls.Conn, *bufio.Reader) {
				c := g.transparent(t, g.grant(t, id, 1).Token)
				r := bufio.NewReader(c)
				denied(t, c, r)
				return c, r
			}
			revoked, revokedReader := open("build@acme/job")
			other, otherReader := open("other")
			leases, err := g.leases.List(t.Context(), "", "build@acme/job")
			if err != nil || len(leases) != 1 {
				t.Fatalf("leases = %v, %v", leases, err)
			}
			if err := revoke(t.Context(), g.leases, leases[0]); err != nil {
				t.Fatal(err)
			}
			if _, err := revokedReader.ReadByte(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("the stream of a revoked lease is open: %v", err)
			}
			_ = revoked.Close()
			denied(t, other, otherReader)
		})
	}
}

// A lease of the same store that Grant did not make does not get in.
func TestGuideForeignLease(t *testing.T) {
	t.Parallel()
	g := serveGuide(t)
	ctx := t.Context()
	enrollment, _, err := g.leases.CreateEnrollment(ctx, identity.EnrollmentInput{
		Claims: identity.Claims{WorkloadID: "agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	foreign, _, err := g.leases.Enroll(ctx, enrollment, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	for _, service := range []relay.Service{relay.TCP, relay.DNS} {
		if _, ok := g.relay.stream(t, foreign, service, 443, ""); ok {
			t.Errorf("service %v: a lease that Grant did not make got in", service)
		}
	}
	if _, err := g.access.identity(ctx, foreign); err == nil {
		t.Error("it has a gateway identity")
	}
}

func TestGuideIdentityID(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2][2]string{
		{{"a/b", "c"}, {"a", "b/c"}},
		{{"a", "b@tok_1"}, {"a", "b%40tok_1"}},
		{{"a b", "c"}, {"a+b", "c"}},
	} {
		first := identityID(pair[0][0], pair[0][1], "tok_2")
		second := identityID(pair[1][0], pair[1][1], "tok_2")
		if first == second {
			t.Errorf("%q and %q are both %q", pair[0], pair[1], first)
		}
	}
	// The lease ID cannot be mistaken for a part of the name.
	if got := identityID("acme", "job@tok_1", "tok_2"); got != "acme/job%40tok_1@tok_2" {
		t.Errorf("identityID = %q", got)
	}
}

type oneAddress struct {
	net.Conn
	token string
}

func (c oneAddress) Token() string { return c.token }
func (oneAddress) Close() error    { return nil }
func (oneAddress) RemoteAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.MustParseAddrPort("[::ffff:192.0.2.1]:4000"))
}

type queued struct {
	net.Listener
	conns []net.Conn
}

func (q *queued) Accept() (net.Conn, error) {
	c := q.conns[0]
	q.conns = q.conns[1:]
	return c, nil
}

// A stream that is closed late leaves the entry of the next one from the same
// address alone.
func TestGuideDNSTokens(t *testing.T) {
	t.Parallel()
	names := &dnsTokens{Listener: &queued{conns: []net.Conn{oneAddress{token: "old"}, oneAddress{token: "new"}}}}
	from := netip.MustParseAddrPort("192.0.2.1:4000")
	accept := func() net.Conn {
		c, err := names.Accept()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first, second := accept(), accept()
	for _, step := range []struct {
		close net.Conn
		want  string
	}{{first, "new"}, {second, ""}} {
		if err := step.close.Close(); err != nil {
			t.Fatal(err)
		}
		if got := names.token(from); got != step.want {
			t.Errorf("token = %q, want %q", got, step.want)
		}
	}
}

// What the Access grants gets in, and what it revoked or never granted does
// not, DNS included.
func TestGuideAccess(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	g := serveGuide(t)
	access, r := g.access, g.relay
	first, second := g.grant(t, "job", 1), g.grant(t, "job", 2)

	const request = "GET http://example.test/ HTTP/1.1\r\nHost: example.test\r\n\r\n"
	works := func(token string) bool {
		t.Helper()
		c, dns := r.stream(t, token, relay.DNS, 53, "ok")
		if dns {
			answer := make([]byte, 2)
			if _, err := io.ReadFull(c, answer); err != nil || string(answer) != "ok" {
				t.Fatalf("DNS = %q, %v", answer, err)
			}
		}
		c, proxy := r.stream(t, token, relay.TCP, 3128, request)
		if proxy {
			if got := status(t, c); got != http.StatusForbidden {
				t.Fatalf("proxy = %d", got)
			}
		}
		if dns != proxy {
			t.Fatalf("DNS taken: %v, proxy: %v", dns, proxy)
		}
		return dns
	}
	if !works(first.Token) || !works(second.Token) {
		t.Fatal("a granted token does not work")
	}
	g.mu.Lock()
	if len(g.decided) != 2 || g.decided[0]["generation"] != "1" || g.decided[0]["policies"] != "registry" {
		t.Errorf("the decider saw %v", g.decided)
	}
	g.mu.Unlock()
	if works("nobody") {
		t.Error("a made-up token works")
	}
	if _, _, err := first.Renew(ctx); err != nil {
		t.Errorf("Renew = %v", err)
	}

	// Transparent TLS, checked against the roots of the grant.
	g.roots = x509.NewCertPool()
	g.roots.AppendCertsFromPEM(first.Roots.PEM())
	inner := g.transparent(t, first.Token)
	denied(t, inner, bufio.NewReader(inner))

	// A DNS stream that stays open over the revocation.
	open, ok := r.stream(t, first.Token, relay.DNS, 53, "ok")
	answer := func() string {
		b := make([]byte, 2)
		if _, err := io.ReadFull(open, b); err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if !ok || answer() != "ok" {
		t.Fatal("no DNS stream")
	}

	// Revoked by the Runner's Grant; it can be repeated.
	for range 2 {
		if err := first.Revoke(ctx); err != nil {
			t.Fatalf("Revoke = %v", err)
		}
	}
	if works(first.Token) {
		t.Error("a revoked token works")
	}
	if _, err := io.WriteString(open, "ok"); err != nil {
		t.Fatal(err)
	}
	if got := answer(); got != "no" {
		t.Errorf("a query on the open stream = %q", got)
	}
	if _, _, err := first.Renew(ctx); err == nil {
		t.Error("a revoked grant was renewed")
	}
	if !works(second.Token) {
		t.Error("another start of the ID was revoked too")
	}

	// By ID and generation, as after a crash.
	if err := access.RevokeStart(ctx, "", "job", 1); err != nil || !works(second.Token) {
		t.Errorf("RevokeStart of the first = %v, and the second is gone", err)
	}
	if err := access.RevokeStart(ctx, "", "job", 2); err != nil || works(second.Token) {
		t.Errorf("RevokeStart of the second = %v, and it works", err)
	}
	e := newEnv(t)
	if _, err := sweep(ctx, e.runner(t), access, known{}, slog.New(slog.DiscardHandler)); err != nil {
		t.Errorf("sweep = %v", err)
	}
}

// The guide's Sweep with one leftover, at program start: serve has not built
// the gateway yet.
func TestGuideSweepBeforeServe(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	authority, err := ca.New(ca.NewMemory(), catest.NewSealer())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authority.Create(ctx, "default", ca.Spec{}); err != nil {
		t.Fatal(err)
	}
	access := &Access{CA: authority}
	leases, err := access.newIdentities(
		token.NewMemoryStore[identity.Claims](), token.NewMemoryStore[identity.Claims]())
	if err != nil {
		t.Fatal(err)
	}
	access.Identity = leases
	e := newEnv(t)
	// The process that crashed, as far as the platform and the store know.
	crashed, err := workload.New(e.platform, e.binaries, access)
	if err != nil {
		t.Fatal(err)
	}
	start(t, crashed, spec())
	if held, err := leases.List(ctx, "", ""); err != nil || len(held) != 1 {
		t.Fatalf("leases = %v, %v", held, err)
	}
	removed, err := sweep(ctx, e.runner(t), access, known{}, slog.New(slog.DiscardHandler))
	if err != nil || removed != 1 {
		t.Errorf("sweep = %d, %v", removed, err)
	}
	if held, err := leases.List(ctx, "", ""); err != nil || len(held) != 0 {
		t.Errorf("leases left = %v, %v", held, err)
	}
	e.nothingLeft(t)
	// A lease that the store has purged is revoked already.
	if err := access.revoke(ctx, "", "job", "tok_purged"); err != nil {
		t.Errorf("revoke of a lease that is gone = %v", err)
	}
}
