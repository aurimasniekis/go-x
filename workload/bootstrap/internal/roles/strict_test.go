package roles_test

// The way of a workload without a network, on the loopback: client, relay role,
// Unix socket, pipe role, and a relay.Listener with TLS.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/roles"
)

const goodToken = "good-token"

var errBadToken = errors.New("unknown token")

// socketDir returns a private directory with a short name: a socket path is
// short.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "p") //nolint:usetesting // t.TempDir is too long for a socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func loopback(t *testing.T) net.Listener {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// record copies between whoever connects and address, and keeps all bytes:
// what the pipe carries.
func record(t *testing.T, address string, seen *safeBuffer) string {
	t.Helper()
	l := loopback(t)
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", address)
			if err != nil {
				_ = in.Close()
				continue
			}
			for _, way := range [][2]net.Conn{{in, out}, {out, in}} {
				go func() {
					_, _ = io.Copy(way[0], io.TeeReader(way[1], seen))
					_, _ = way[0].Close(), way[1].Close()
				}()
			}
		}
	}()
	return l.Addr().String()
}

// dispatch hands the streams of one port of the relay to TLS.
type dispatch struct {
	net.Listener

	tlsPort uint16
	tls     *tls.Config
}

func (d dispatch) Accept() (net.Conn, error) {
	c, err := d.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if netip.MustParseAddrPort(c.LocalAddr().String()).Port() == d.tlsPort {
		return tls.Server(c, d.tls), nil
	}
	return c, nil
}

// answerDNS answers every A question with 192.0.2.7, over one stream.
func answerDNS(c net.Conn) {
	defer func() { _ = c.Close() }()
	for {
		var size [2]byte
		if _, err := io.ReadFull(c, size[:]); err != nil {
			return
		}
		q := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(c, q); err != nil || len(q) < 12 {
			return
		}
		end := 12
		for end < len(q) && q[end] != 0 {
			end += int(q[end]) + 1
		}
		end += 5 // the zero label, the type and the class
		if end > len(q) {
			return
		}
		answers := byte(0)
		if q[end-3] == 1 {
			answers = 1
		}
		a := append([]byte{q[0], q[1], 0x81, 0x80, 0, 1, 0, answers, 0, 0, 0, 0}, q[12:end]...)
		if answers == 1 {
			a = append(a, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 5, 0, 4, 192, 0, 2, 7)
		}
		if _, err := c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(a))), a...)); err != nil {
			return
		}
	}
}

type sandbox struct {
	// addresses of the relay, by "network port".
	relay map[string]string
	// client trusts the certificate that the gateway shows the workload.
	client  *tls.Config
	refused chan string
	carried *safeBuffer
	pipeLog *safeBuffer
}

// newSandbox starts a gateway, the pipe role and the relay role, with token in
// the relay's token file.
func newSandbox(t *testing.T, token string) sandbox {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the relay binds to an interface only on Linux")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	s := sandbox{relay: map[string]string{}, refused: make(chan string, 64), carried: &safeBuffer{}, pipeLog: &safeBuffer{}}

	gatewayConfig, roots := gatewayTLS(t)
	inner := loopback(t)
	gateway, err := relay.NewListener(inner, gatewayConfig, relay.WithAuthorizer(
		func(_ context.Context, got string, _ relay.Service, _ netip.AddrPort) error {
			if got != goodToken {
				select {
				case s.refused <- got:
				default:
				}
				return errBadToken
			}
			return nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = gateway.Serve(ctx)
	}()

	socket := filepath.Join(socketDir(t), "s")
	document, err := bootstrap.PipeConfig{Socket: socket, Address: record(t, inner.Addr().String(), s.carried)}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	pipeDir := t.TempDir()
	writeFile(t, pipeDir, bootstrap.PipeConfigFile, string(document))
	// run starts a role and returns the channel of its exit code.
	run := func(p roles.Process, args ...string) chan int {
		exited := make(chan int, 1)
		p.Args = args
		go func() { exited <- roles.Main(ctx, p) }()
		t.Cleanup(func() {
			cancel()
			if code := <-exited; code != 0 {
				t.Errorf("%s: exit = %d", args[0], code)
			}
		})
		return exited
	}
	t.Cleanup(func() { <-served })
	t.Cleanup(cancel)
	piping := &lineSignal{safeBuffer: s.pipeLog, line: "bootstrap: piping", seen: make(chan struct{})}
	pipeExit := run(roles.Process{Stdout: piping, Stderr: piping}, "pipe", "--config", pipeDir)
	select {
	case <-piping.seen:
	case code := <-pipeExit:
		pipeExit <- code
		t.Fatalf("pipe: exit = %d: %s", code, s.pipeLog.String())
	}

	// The relay's gateway is a name that resolves nowhere: only the socket
	// leads there.
	dir := relayDir(t, bootstrap.RelayConfig{
		Listen: netip.MustParseAddr("127.0.0.1"), Ports: []uint16{80, 443}, DNS: true,
		Gateway: "gateway.example.com:7443", GatewaySocket: socket,
	}, roots, token)
	listening := make(chan struct{})
	// The test may not bind low ports: the relay gets others for them.
	remapped := func(ctx context.Context, c relay.ClientConfig) error {
		c.ListenStream = func(ctx context.Context, network, address string) (net.Listener, error) {
			l, err := (&net.ListenConfig{}).Listen(ctx, network, "127.0.0.1:0")
			if err == nil {
				s.relay["tcp "+port(address)] = l.Addr().String()
			}
			return l, err
		}
		c.ListenPacket = func(ctx context.Context, network, address string) (net.PacketConn, error) {
			pc, err := (&net.ListenConfig{}).ListenPacket(ctx, network, "127.0.0.1:0")
			if err == nil {
				s.relay["udp "+port(address)] = pc.LocalAddr().String()
				close(listening) // the last one that is opened
			}
			return pc, err
		}
		return relay.Run(ctx, c)
	}
	var relayLog safeBuffer
	relayExit := run(roles.Process{Stdout: &relayLog, Stderr: &relayLog, Relay: remapped}, "relay", "--config", dir)
	select {
	case <-listening:
	case code := <-relayExit:
		relayExit <- code
		t.Fatalf("relay: exit = %d: %s", code, relayLog.String())
	}

	workloadConfig, workloadRoots := gatewayTLS(t)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(workloadRoots))
	s.client = &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: "gateway.example.com"}

	tlsPort := netip.MustParseAddrPort(s.relay["tcp 443"]).Port()
	server := &http.Server{ReadHeaderTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind := "plain"
		if r.TLS != nil {
			kind = "tls"
		}
		_, _ = io.WriteString(w, kind+" answer to "+r.URL.Path) //nolint:gosec // G705: plain text to the test's own client
	})}
	go func() {
		_ = server.Serve(dispatch{Listener: gateway.Service(relay.TCP), tlsPort: tlsPort, tls: workloadConfig})
	}()
	t.Cleanup(func() { _ = server.Close() })
	go func() {
		for {
			c, err := gateway.Service(relay.DNS).Accept()
			if err != nil {
				return
			}
			go answerDNS(c)
		}
	}()
	return s
}

func port(address string) string {
	_, p, _ := net.SplitHostPort(address)
	return p
}

// lineSignal closes seen when line was written.
type lineSignal struct {
	*safeBuffer

	line string
	seen chan struct{}
	once sync.Once
}

func (l *lineSignal) Write(p []byte) (int, error) {
	n, err := l.safeBuffer.Write(p)
	if strings.Contains(string(p), l.line) {
		l.once.Do(func() { close(l.seen) })
	}
	return n, err
}

// get asks for path over a connection to the relay's port.
func (s sandbox) get(t *testing.T, port, path string, config *tls.Config) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.relay["tcp "+port])
	if err != nil {
		return "", err
	}
	defer func() { _ = c.Close() }()
	deadline, _ := ctx.Deadline()
	if err := c.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if config != nil {
		c = tls.Client(c, config)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://gateway.example.com"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := request.Write(c); err != nil {
		return "", err
	}
	response, err := http.ReadResponse(bufio.NewReader(c), request)
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	return string(body), err
}

// lookup asks the relay's DNS over network, "udp" or "tcp".
func (s sandbox) lookup(t *testing.T, network string) ([]netip.Addr, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, s.relay[network+" 53"])
	}}
	return resolver.LookupNetIP(ctx, "ip4", "allowed.example.com.")
}

func TestWayThroughSocket(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, goodToken)
	for _, tt := range []struct {
		port   string
		config *tls.Config
		want   string
	}{
		{"80", nil, "plain answer to /secret-path"},
		{"443", s.client, "tls answer to /secret-path"},
	} {
		if got, err := s.get(t, tt.port, "/secret-path", tt.config); err != nil || got != tt.want {
			t.Errorf("port %s: %q, %v; pipe: %s", tt.port, got, err, s.pipeLog.String())
		}
	}
	for _, network := range []string{"udp", "tcp"} {
		got, err := s.lookup(t, network)
		if err != nil || len(got) != 1 || got[0].Unmap() != netip.MustParseAddr("192.0.2.7") {
			t.Errorf("DNS over %s: %v, %v", network, got, err)
		}
	}
	// What the pipe carried is TLS: no token, no request and no answer.
	carried := []byte(s.carried.String())
	if len(carried) == 0 {
		t.Fatal("the pipe carried nothing")
	}
	for _, plain := range []string{goodToken, "secret-path", "answer to", "allowed"} {
		if bytes.Contains(carried, []byte(plain)) {
			t.Errorf("the pipe carried %q in the clear", plain)
		}
	}
}

func TestWayThroughSocketRefusedToken(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, "wrong-token")
	if got, err := s.get(t, "80", "/", nil); err == nil {
		t.Errorf("HTTP answered %q", got)
	}
	if got, err := s.get(t, "443", "/", s.client); err == nil {
		t.Errorf("TLS answered %q", got)
	}
	for _, network := range []string{"udp", "tcp"} {
		if got, err := s.lookup(t, network); err == nil {
			t.Errorf("DNS over %s answered %v", network, got)
		}
	}
	select {
	case token := <-s.refused:
		if token != "wrong-token" {
			t.Errorf("refused %q", token)
		}
	default:
		t.Error("the gateway was not asked")
	}
}

// With the default listeners the relay binds to the loopback interface, the only
// one of a workload without a network.
func TestRelayRoleBindsToLoopback(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the relay binds to an interface only on Linux")
	}
	_, roots := gatewayTLS(t)
	// Nothing listens on the socket: the connection is cut, not answered.
	startRelayAndExpectCut(t, roots, "gateway.example.com:7443", "/nowhere/s")
}

// With a socket the relay never dials the gateway's address itself, also when
// the socket is missing or refuses.
func TestRelayRoleDoesNotDialGatewayDirectly(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the relay binds to an interface only on Linux")
	}
	// As a killed pipe leaves it: the file is there, nothing listens.
	refusing := filepath.Join(socketDir(t), "s")
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: refusing, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	old.SetUnlinkOnClose(false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	for name, socket := range map[string]string{"missing": filepath.Join(socketDir(t), "s"), "refusing": refusing} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gateway := loopback(t)
			var direct atomic.Int32
			go func() {
				for {
					c, err := gateway.Accept()
					if err != nil {
						return
					}
					direct.Add(1) // before the close that the relay waits for
					_ = c.Close()
				}
			}()
			_, roots := gatewayTLS(t)
			startRelayAndExpectCut(t, roots, gateway.Addr().String(), socket)
			if n := direct.Load(); n != 0 {
				t.Errorf("%d connections to the gateway's address", n)
			}
		})
	}
}

// The name that is verified through the socket is the one of the configuration.
func TestRelayRoleVerifiesNameThroughSocket(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the relay binds to an interface only on Linux")
	}
	server, roots := gatewayTLS(t)
	for name, tt := range map[string]struct {
		gateway, serverName string
		ok                  bool
	}{
		"another host":        {"other.example.com:7443", "", false},
		"another server name": {"gateway.example.com:7443", "other.example.com", false},
		"server name":         {"other.example.com:7443", "gateway.example.com", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			socket := filepath.Join(socketDir(t), "s")
			l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = l.Close() })
			handshake := make(chan error, 1)
			go func() {
				c, err := l.Accept()
				if err != nil {
					handshake <- err
					return
				}
				defer func() { _ = c.Close() }()
				s := tls.Server(c, server)
				// With TLS 1.3 the server is done before the client has
				// verified: only a read shows a refusal.
				_, err = s.Read(make([]byte, 1))
				handshake <- err
			}()
			startRelayAndExpectCut(t, roots, tt.gateway, socket, tt.serverName)
			if err := <-handshake; (err == nil) != tt.ok {
				t.Errorf("handshake and first byte: %v; want ok = %v", err, tt.ok)
			}
		})
	}
}

// startRelayAndExpectCut runs the relay role with the default listeners on a
// free port, connects to it and reads until the relay cuts the connection. Then
// it stops the role.
func startRelayAndExpectCut(t *testing.T, roots, gateway, socket string, serverName ...string) {
	t.Helper()
	low := freePort(t)
	c := bootstrap.RelayConfig{
		Listen: netip.MustParseAddr("127.0.0.1"), Ports: []uint16{low},
		Gateway: gateway, GatewaySocket: socket,
	}
	if len(serverName) > 0 {
		c.ServerName = serverName[0]
	}
	dir := relayDir(t, c, roots, "t")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	exited := make(chan int, 1)
	var log safeBuffer
	go func() {
		exited <- roles.Main(ctx, roles.Process{Args: []string{"relay", "--config", dir}, Stdout: &log, Stderr: &log, Relay: relay.Run})
	}()
	address := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), low).String()
	var conn net.Conn
	for {
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
		if err == nil {
			conn = c
			break
		}
		select {
		case code := <-exited:
			t.Fatalf("exit = %d: %s", code, log.String())
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		default:
			runtime.Gosched()
		}
	}
	defer func() { _ = conn.Close() }()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Errorf("read %d, %v", n, err)
	}
	cancel()
	if code := <-exited; code != 0 {
		t.Errorf("exit = %d: %s", code, log.String())
	}
}

func TestPipeRoleRefuses(t *testing.T) {
	t.Parallel()
	file := filepath.Join(socketDir(t), "s")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	quoted := `"` + filepath.Join(socketDir(t), "s") + `"`
	tests := map[string]string{
		"no document":         "",
		"unknown protocol":    `{"protocol":2}`,
		"no address":          `{"protocol":1,"socket":` + quoted + `}`,
		"two addresses":       `{"protocol":1,"socket":` + quoted + `,"address":"127.0.0.1:1,127.0.0.1:2"}`,
		"a second member":     `{"protocol":1,"socket":` + quoted + `,"address":"127.0.0.1:1","address":"127.0.0.1:2"}`,
		"a file at the path":  `{"protocol":1,"socket":"` + file + `","address":"127.0.0.1:1"}`,
		"relay configuration": `{"protocol":1,"listen":"127.0.0.1","gateway":"a:1"}`,
	}
	for name, document := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if document != "" {
				writeFile(t, dir, bootstrap.PipeConfigFile, document)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			code, _, errOut := process(ctx, roles.Process{}, "pipe", "--config", dir)
			if code != bootstrap.ExitError || !strings.HasPrefix(errOut, "bootstrap: ") || strings.Contains(errOut, "piping") {
				t.Errorf("exit = %d: %s", code, errOut)
			}
		})
	}
	if code, _, _ := process(t.Context(), roles.Process{}, "pipe", "now"); code != bootstrap.ExitError {
		t.Errorf("with an argument: %d", code)
	}
}
