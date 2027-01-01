package relay_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
)

const testToken = "tok-secret-7f3a9c2e51" //nolint:gosec // G101: a made-up token the tests look for

var loopback = netip.MustParseAddr("127.0.0.1")

// pki returns a server and a client configuration that trust each other, for
// the name "gateway.test" and 127.0.0.1.
func pki(tb testing.TB) (server, client *tls.Config) {
	tb.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "gateway.test"},
		DNSNames:              []string{"gateway.test"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:             time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:              time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		tb.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		tb.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	server = &tls.Config{
		MinVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		SessionTicketsDisabled: true,
	}
	client = &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots}
	return server, client
}

func listenTCP(tb testing.TB, address string) net.Listener {
	tb.Helper()
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", address)
	if err != nil {
		tb.Fatal(err)
	}
	return l
}

type gateway struct {
	l    *relay.Listener
	addr string
	stop func()
}

// startGateway serves a relay listener on loopback.
func startGateway(tb testing.TB, address string, server *tls.Config, opts ...relay.ListenerOption) gateway {
	tb.Helper()
	inner := listenTCP(tb, address)
	l, err := relay.NewListener(inner, server, opts...)
	if err != nil {
		tb.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = l.Serve(ctx)
	}()
	stop := sync.OnceFunc(func() { cancel(); <-done })
	tb.Cleanup(stop)
	return gateway{l: l, addr: inner.Addr().String(), stop: stop}
}

type workloadRelay struct {
	tcp  map[uint16]string // configured port to the address really listened on
	udp  string
	stop func()
	err  func() error

	mu     sync.Mutex
	dialed []string
}

func (r *workloadRelay) dials() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.dialed...)
}

// startRelay runs a relay on loopback. Every configured port, 53 included, is
// listened on at a free one.
func startRelay(tb testing.TB, c relay.ClientConfig) *workloadRelay {
	tb.Helper()
	r := &workloadRelay{tcp: map[uint16]string{}}
	if !c.Listen.IsValid() {
		c.Listen = loopback
	}
	if c.Token == nil {
		c.Token = func(context.Context) (string, error) { return testToken, nil }
	}
	want := len(c.Ports)
	if c.DNS {
		want += 2
	}
	var ready sync.WaitGroup
	ready.Add(want)
	dial := c.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	c.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		r.mu.Lock()
		r.dialed = append(r.dialed, address)
		r.mu.Unlock()
		return dial(ctx, network, address)
	}
	c.ListenStream = func(ctx context.Context, network, address string) (net.Listener, error) {
		_, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return nil, err
		}
		l, err := (&net.ListenConfig{}).Listen(ctx, network, "127.0.0.1:0")
		if err == nil {
			r.mu.Lock()
			r.tcp[uint16(n)] = l.Addr().String()
			r.mu.Unlock()
			ready.Done()
		}
		return l, err
	}
	c.ListenPacket = func(ctx context.Context, network, _ string) (net.PacketConn, error) {
		pc, err := (&net.ListenConfig{}).ListenPacket(ctx, network, "127.0.0.1:0")
		if err == nil {
			r.udp = pc.LocalAddr().String()
			ready.Done()
		}
		return pc, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = relay.Run(ctx, c)
	}()
	r.stop = sync.OnceFunc(func() { cancel(); <-done })
	r.err = func() error { <-done; return runErr }
	tb.Cleanup(r.stop)
	listening := make(chan struct{})
	go func() { ready.Wait(); close(listening) }()
	select {
	case <-listening:
	case <-done:
		tb.Fatalf("Run ended: %v", runErr)
	}
	return r
}

func dial(tb testing.TB, address string) *net.TCPConn {
	tb.Helper()
	c, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", address)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = c.Close() })
	tc, ok := c.(*net.TCPConn)
	if !ok {
		tb.Fatalf("not TCP: %T", c)
	}
	return tc
}

func accept(tb testing.TB, l net.Listener) *relay.Conn {
	tb.Helper()
	// A limit, since in a synctest bubble the interface check of a relay keeps
	// a wait for nothing from being reported as a deadlock.
	var c net.Conn
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err = l.Accept()
	}()
	select {
	case <-done:
	case <-time.After(time.Hour):
		tb.Fatal("nothing to accept")
	}
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = c.Close() })
	rc, ok := c.(*relay.Conn)
	if !ok {
		tb.Fatalf("Accept returned %T", c)
	}
	return rc
}

func write(tb testing.TB, w io.Writer, s string) {
	tb.Helper()
	if _, err := io.WriteString(w, s); err != nil {
		tb.Fatal(err)
	}
}

func expect(tb testing.TB, r io.Reader, s string) {
	tb.Helper()
	b := make([]byte, len(s))
	if _, err := io.ReadFull(r, b); err != nil {
		tb.Fatalf("reading %q: %v", s, err)
	}
	if string(b) != s {
		tb.Fatalf("read %q, want %q", b, s)
	}
}

func expectEOF(tb testing.TB, r io.Reader) {
	tb.Helper()
	if b, err := io.ReadAll(r); err != nil || len(b) != 0 {
		tb.Fatalf("read %q, %v; want a clean end", b, err)
	}
}

// expectCut asserts that the peer ends the connection, cleanly or not, without
// having sent anything.
func expectCut(tb testing.TB, r io.Reader) {
	tb.Helper()
	if b, _ := io.ReadAll(r); len(b) != 0 {
		tb.Fatalf("read %q from a refused connection", b)
	}
}

// refused connects, sends and asserts that the connection is cut without
// answer. The reset of a refusal can already arrive while connecting.
func refused(tb testing.TB, address, send string) {
	tb.Helper()
	c, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", address)
	if err != nil {
		if !errors.Is(err, syscall.ECONNRESET) {
			tb.Fatal(err)
		}
		return
	}
	defer func() { _ = c.Close() }()
	_, _ = io.WriteString(c, send)
	expectCut(tb, c)
}

// logBuffer is a logger that keeps everything it is given.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *logBuffer) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// dnsQuery builds a query for "a.test" with the given identifier, and with an
// OPT record announcing size if it is not zero.
func dnsQuery(id uint16, size uint16) []byte {
	b := binary.BigEndian.AppendUint16(nil, id)
	b = append(b, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0,
		1, 'a', 4, 't', 'e', 's', 't', 0, 0, 1, 0, 1)
	if size != 0 {
		b[11] = 1
		b = append(b, 0, 0, 41)
		b = binary.BigEndian.AppendUint16(b, size)
		b = append(b, 0, 0, 0, 0, 0, 0)
	}
	return b
}

func readMessage(r io.Reader) ([]byte, error) {
	var size [2]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, err
	}
	b := make([]byte, binary.BigEndian.Uint16(size[:]))
	_, err := io.ReadFull(r, b)
	return b, err
}

func writeMessage(w io.Writer, b []byte) error {
	_, err := w.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(b))), b...))
	return err
}

// --- in-memory transport, for tests under synctest ---

// addrConn gives a pipe end the addresses of a TCP connection.
type addrConn struct {
	net.Conn

	local, remote net.Addr
}

func (c addrConn) LocalAddr() net.Addr  { return c.local }
func (c addrConn) RemoteAddr() net.Addr { return c.remote }

// peer is an address in the network of the loopback listen address.
func peer() *net.TCPAddr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000} }

type pipeListener struct {
	addr   *net.TCPAddr
	remote *net.TCPAddr // of the connections made with dial
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		addr:   &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 443},
		remote: peer(),
		conns:  make(chan net.Conn),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *pipeListener) Addr() net.Addr { return l.addr }

func (l *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- addrConn{Conn: server, local: l.addr, remote: l.remote}:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
