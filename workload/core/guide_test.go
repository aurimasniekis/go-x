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
			return a.revoke(ctx, s.Tenant, lease.ID)
		},
	}, nil
}

// revoke ends one lease.
func (a *Access) revoke(ctx context.Context, tenant, leaseID string) error {
	err := a.Identity.RevokeLease(ctx, tenant, leaseID)
	// Cuts what is open, also when the store failed. A process that only
	// cleans up after a crash may have no gateway.
	if a.Gateway != nil {
		a.Gateway.Disconnect(leaseID)
	}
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
			err = errors.Join(err, a.revoke(ctx, tenant, lease.ID))
		}
	}
	return err
}

type connKey struct{}

// authorize is the relay listener's answer to "may this stream in at all?".
// It is asked for every service, also DNS, which nothing else checks.
func (a *Access) authorize(ctx context.Context, token string, _ relay.Service, _ netip.AddrPort) error {
	_, err := a.Identity.Authenticate(ctx, token, netip.Addr{})
	return err
}

// identify is the gateway's answer to "whose connection is this?".
func (a *Access) identify(ctx context.Context, c net.Conn) (gateway.Identity, error) {
	stream, ok := c.(*relay.Conn)
	if !ok {
		return gateway.Identity{}, errors.New("not a relayed connection")
	}
	lease, err := a.Identity.Authenticate(ctx, stream.Token(), netip.Addr{})
	if err != nil {
		return gateway.Identity{}, err
	}
	return gateway.Identity{
		ID: lease.ID, Tenant: lease.Claims.Tenant,
		Attributes: lease.Claims.Attributes, ExpiresAt: lease.ExpiresAt,
	}, nil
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

func serve(ctx context.Context, access *Access, tcpListener net.Listener, tlsConfig *tls.Config,
	decider gateway.Decider, dnsServer dnsService, errs chan<- error,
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
	go func() { errs <- dnsServer.Serve(ctx, relays.Service(relay.DNS)) }()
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

// echoDNS stands in for the DNS server: it answers two bytes with the same.
type echoDNS struct{}

func (echoDNS) Serve(ctx context.Context, l net.Listener) error {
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
			if _, err := io.ReadFull(c, b); err == nil {
				_, _ = c.Write(b)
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

// The Access of the guide, with the released identity store, CA, gateway and
// relay listener: what it grants gets in, and what it revoked or never granted
// does not, DNS included.
func TestGuideAccess(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	authority, err := ca.New(ca.NewMemory(), catest.NewSealer())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authority.Create(ctx, "default", ca.Spec{}); err != nil {
		t.Fatal(err)
	}
	leases, err := identity.New(token.NewMemoryStore[identity.Claims](), token.NewMemoryStore[identity.Claims]())
	if err != nil {
		t.Fatal(err)
	}
	access := &Access{Identity: leases, CA: authority, Policies: map[string]bool{"registry": true}}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := authority.Certificate(ctx, "", "relay.test")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var decided []map[string]string
	decider := gateway.DeciderFunc(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		mu.Lock()
		defer mu.Unlock()
		if op.Method == "" { // a connection, such as the TLS one that is inspected
			return gateway.Verdict{Allow: true}, nil
		}
		decided = append(decided, op.Identity.Attributes)
		return gateway.Verdict{Reason: "the test denies every request"}, nil
	})
	errs := make(chan error, 4)
	err = serve(ctx, access, listener, &tls.Config{Certificates: []tls.Certificate{*certificate}}, decider, echoDNS{}, errs)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		for range 4 {
			t.Log(<-errs)
		}
	}()

	grant := func(id string, generation int64) (workload.Grant, *x509.CertPool) {
		g, err := access.Grant(ctx, workload.Start{
			Spec: workload.Spec{
				ID: id, Image: "image", Policies: []string{"registry"},
				Gateway: workload.Gateway{TLS: workload.TLSRequired},
			},
			Generation: generation,
		})
		if err != nil {
			t.Fatal(err)
		}
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(g.Roots.PEM())
		return g, pool
	}
	first, roots := grant("job", 1)
	second, _ := grant("job", 2)
	r := relayed{listener.Addr().String(), &tls.Config{RootCAs: roots, ServerName: "relay.test", MinVersion: tls.VersionTLS13}}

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
	mu.Lock()
	if len(decided) != 2 || decided[0]["generation"] != "1" || decided[0]["policies"] != "registry" {
		t.Errorf("the decider saw %v", decided)
	}
	mu.Unlock()
	if works("nobody") {
		t.Error("a made-up token works")
	}
	if _, _, err := first.Renew(ctx); err != nil {
		t.Errorf("Renew = %v", err)
	}

	// Transparent TLS, checked against the roots of the grant.
	c, err := (&tls.Dialer{Config: r.tls}).DialContext(ctx, "tcp", r.address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	inner := tls.Client(&framed{Conn: c, token: first.Token, port: 443},
		&tls.Config{RootCAs: roots, ServerName: "example.test", MinVersion: tls.VersionTLS12})
	if _, err := io.WriteString(inner, "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if got := status(t, inner); got != http.StatusForbidden {
		t.Errorf("transparent = %d", got)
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
	leases, err := identity.New(token.NewMemoryStore[identity.Claims](), token.NewMemoryStore[identity.Claims]())
	if err != nil {
		t.Fatal(err)
	}
	access := &Access{Identity: leases, CA: authority}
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
	if err := access.revoke(ctx, "", "tok_purged"); err != nil {
		t.Errorf("revoke of a lease that is gone = %v", err)
	}
}
