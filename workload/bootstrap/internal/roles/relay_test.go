package roles_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/netip"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/roles"
)

// gatewayTLS returns the certificate of a gateway at 127.0.0.1 and the CA as
// PEM.
func gatewayTLS(t *testing.T) (*tls.Config, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "gateway"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, DNSNames: []string{"gateway.example.com"},
		NotBefore: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	return c, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// freePort returns a port of the loopback that nothing listens on.
func freePort(t *testing.T) uint16 {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := netip.MustParseAddrPort(l.Addr().String()).Port()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func relayDir(t *testing.T, c bootstrap.RelayConfig, roots, token string) string {
	t.Helper()
	content, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile(t, dir, bootstrap.RelayConfigFile, string(content))
	writeFile(t, dir, bootstrap.RootsFile, roots)
	writeFile(t, dir, bootstrap.TokenFile, token)
	return dir
}

// safeBuffer collects the log of a relay that runs beside the test.
type safeBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// The role relays a connection to a gateway, with the token of the file, which
// is read again for every stream.
func TestRelayRole(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the relay binds to an interface only on Linux")
	}
	serverTLS, roots := gatewayTLS(t)
	inner, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := relay.NewListener(inner, serverTLS)
	if err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	dir := relayDir(t, bootstrap.RelayConfig{
		Listen: netip.MustParseAddr("127.0.0.1"), Ports: []uint16{port}, Gateway: inner.Addr().String(),
	}, roots, "first-token\n")

	// A stream that never arrives ends the test here, not at its timeout: the
	// gateway stops serving, which ends Accept.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- gateway.Serve(ctx) }()

	// Run says when the relay listens, which relay.Run does not.
	listening := make(chan struct{})
	run := func(ctx context.Context, c relay.ClientConfig) error {
		c.ListenStream = func(ctx context.Context, network, address string) (net.Listener, error) {
			l, err := (&net.ListenConfig{}).Listen(ctx, network, address)
			if err == nil {
				close(listening)
			}
			return l, err
		}
		return relay.Run(ctx, c)
	}
	var log safeBuffer
	exited := make(chan int, 1)
	go func() {
		exited <- roles.Main(ctx, roles.Process{Args: []string{"relay", "--config", dir}, Stdout: &log, Stderr: &log, Relay: run})
	}()
	select {
	case <-listening:
	case code := <-exited:
		t.Fatalf("exit = %d: %s", code, log.String())
	}

	for _, token := range []string{"first-token", "second-token"} {
		writeFile(t, dir, bootstrap.TokenFile, token+"\n")
		workload, err := (&net.Dialer{}).DialContext(ctx, "tcp", netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port).String())
		if err != nil {
			t.Fatal(err)
		}
		accepted, err := gateway.Service(relay.TCP).Accept()
		if err != nil {
			t.Fatalf("no stream: %v: %s", err, log.String())
		}
		conn, ok := accepted.(*relay.Conn)
		if !ok || conn.Token() != token {
			t.Fatalf("token of the stream is not %q", token)
		}
		deadline, _ := ctx.Deadline()
		if err := errors.Join(workload.SetDeadline(deadline), conn.SetDeadline(deadline)); err != nil {
			t.Fatal(err)
		}
		if _, err := workload.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, 4)
		if _, err := io.ReadFull(conn, got); err != nil || string(got) != "ping" {
			t.Fatalf("read %q: %v", got, err)
		}
		if err := errors.Join(workload.Close(), conn.Close()); err != nil {
			t.Fatal(err)
		}
	}

	cancel()
	if code := <-exited; code != 0 {
		t.Errorf("exit = %d: %s", code, log.String())
	}
	if err := <-served; err != nil && !errors.Is(err, context.Canceled) {
		t.Log(err)
	}
	if strings.Contains(log.String(), "-token") {
		t.Errorf("a token in the log: %s", log.String())
	}
}

func TestRelayRoleExitCodes(t *testing.T) {
	t.Parallel()
	_, roots := gatewayTLS(t)
	dir := relayDir(t, bootstrap.RelayConfig{
		Listen: netip.MustParseAddr("127.0.0.1"), Ports: []uint16{443}, Gateway: "127.0.0.1:1",
		ServerName: "gateway.example.com", DNS: true,
		Sources: []netip.Prefix{netip.MustParsePrefix("10.90.1.0/24")},
	}, roots, "t")
	// Files that the document names by an absolute path are read from there.
	elsewhere := t.TempDir()
	document, err := bootstrap.RelayConfig{
		Listen: netip.MustParseAddr("127.0.0.1"), Ports: []uint16{443}, Gateway: "127.0.0.1:1",
		RootsFile: writeFile(t, elsewhere, "ca", roots), TokenFile: writeFile(t, elsewhere, "secret", "other"),
	}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	absolute := t.TempDir()
	writeFile(t, absolute, bootstrap.RelayConfigFile, string(document))
	t.Run("absolute paths", func(t *testing.T) {
		t.Parallel()
		var token string
		run := func(ctx context.Context, c relay.ClientConfig) (err error) {
			token, err = c.Token(ctx)
			return err
		}
		code, _, errOut := process(t.Context(), roles.Process{Relay: run}, "relay", "--config", absolute)
		if code != 0 || token != "other" {
			t.Errorf("exit = %d, token of %d bytes: %s", code, len(token), errOut)
		}
	})
	tests := map[string]struct {
		err  error
		code int
	}{
		"interface lost": {relay.ErrInterfaceLost, bootstrap.ExitInterfaceLost},
		"invalid":        {relay.ErrInvalidConfig, bootstrap.ExitError},
		"ended":          {nil, 0},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got relay.ClientConfig
			run := func(_ context.Context, c relay.ClientConfig) error { got = c; return tt.err }
			code, _, errOut := process(t.Context(), roles.Process{Relay: run}, "relay", "--config", dir)
			if code != tt.code {
				t.Errorf("exit = %d, want %d: %s", code, tt.code, errOut)
			}
			if got.TLS.ServerName != "gateway.example.com" || got.TLS.RootCAs == nil || got.TLS.InsecureSkipVerify ||
				got.TLS.MinVersion != tls.VersionTLS13 {
				t.Errorf("TLS = %+v", got.TLS)
			}
			if token, err := got.Token(t.Context()); err != nil || token != "t" {
				t.Errorf("Token = %d bytes, %v", len(token), err)
			}
			if got.Logger == nil {
				t.Error("no logger")
			}
			// The rest is compared as a whole.
			got.TLS, got.Token, got.Logger = nil, nil, nil
			want := relay.ClientConfig{
				Listen: netip.MustParseAddr("127.0.0.1"), Ports: []uint16{443}, Gateway: "127.0.0.1:1", DNS: true,
				Sources: []netip.Prefix{netip.MustParsePrefix("10.90.1.0/24")},
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("config = %+v, want %+v", got, want)
			}
		})
	}
}

// SIGTERM and SIGINT end a running relay in order. The test signals its own
// process, so it is not parallel.
func TestRelayRoleStopsOnSignal(t *testing.T) { //nolint:paralleltest // signals the process
	_, roots := gatewayTLS(t)
	dir := relayDir(t, bootstrap.RelayConfig{
		Listen: netip.MustParseAddr("127.0.0.1"), Ports: []uint16{443}, Gateway: "127.0.0.1:1",
	}, roots, "t")
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		run := func(ctx context.Context, _ relay.ClientConfig) error {
			if err := syscall.Kill(os.Getpid(), sig); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		}
		code, _, errOut := process(ctx, roles.Process{Relay: run}, "relay", "--config", dir)
		// The deadline of ctx would end it too.
		if code != 0 || ctx.Err() != nil {
			t.Errorf("%s: exit = %d, %v: %s", sig, code, ctx.Err(), errOut)
		}
		cancel()
	}
}

func TestRelayRoleRefuses(t *testing.T) {
	t.Parallel()
	_, roots := gatewayTLS(t)
	good := bootstrap.RelayConfig{Listen: netip.MustParseAddr("127.0.0.1"), Ports: []uint16{443}, Gateway: "127.0.0.1:1"}
	without := func(name string) string {
		dir := relayDir(t, good, roots, "t")
		if err := os.Remove(dir + "/" + name); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	newer := t.TempDir()
	writeFile(t, newer, bootstrap.RelayConfigFile, `{"protocol":2}`)
	tests := map[string]string{
		"unknown protocol": newer,
		"no document":      without(bootstrap.RelayConfigFile),
		"no roots":         without(bootstrap.RootsFile),
		"no token":         without(bootstrap.TokenFile),
		"empty token":      relayDir(t, good, roots, "\n"),
		"long token":       relayDir(t, good, roots, strings.Repeat("s", relay.MaxTokenLength+1)),
		"roots are no PEM": relayDir(t, good, "secret", "t"),
		"roots with a key": relayDir(t, good, roots+"-----BEGIN PRIVATE KEY-----\nsecret\n-----END PRIVATE KEY-----\n", "t"),
	}
	for name, dir := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := func(context.Context, relay.ClientConfig) error {
				t.Error("the relay ran")
				return nil
			}
			code, _, errOut := process(t.Context(), roles.Process{Relay: run}, "relay", "--config", dir)
			if code != bootstrap.ExitError || errOut == "" || strings.Contains(errOut, "secret") || strings.Contains(errOut, "sssss") {
				t.Errorf("exit = %d: %s", code, errOut)
			}
		})
	}
	// The relay itself refuses what it cannot confine itself to.
	unspecified := good
	unspecified.Listen = netip.MustParseAddr("0.0.0.0")
	code, _, errOut := process(t.Context(), roles.Process{Relay: relay.Run}, "relay", "--config", relayDir(t, unspecified, roots, "t"))
	if code != bootstrap.ExitError {
		t.Errorf("unspecified address: exit = %d: %s", code, errOut)
	}
	if code, _, _ := process(t.Context(), roles.Process{}, "relay", "now"); code != bootstrap.ExitError {
		t.Errorf("with an argument: %d", code)
	}
}
