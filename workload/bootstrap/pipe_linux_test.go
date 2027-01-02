//go:build linux

package bootstrap_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
)

// testCertificate returns the TLS configurations of a gateway with the name
// gateway.example.com, and of who trusts it.
func testCertificate(t *testing.T) (server, client *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"gateway.example.com"},
		NotBefore: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(certificate)
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
		&tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, ServerName: "gateway.example.com"}
}

// transfer is a workload connection through a relay, the pipe role of the built
// binary and a gateway, in the middle of an answer.
type transfer struct {
	workload, gateway net.Conn
}

func beginTransfer(t *testing.T, relayed string, gateway *relay.Listener) transfer {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	w, err := (&net.Dialer{}).DialContext(ctx, "tcp", relayed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	g, err := gateway.Service(relay.TCP).Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })
	deadline, _ := ctx.Deadline()
	if err := errors.Join(w.SetDeadline(deadline), g.SetDeadline(deadline)); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Write([]byte("half of the answer")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(w, make([]byte, len("half of the answer"))); err != nil {
		t.Fatal(err)
	}
	return transfer{workload: w, gateway: g}
}

// cut expects both ends to see a failure, not the end of the answer.
func (x transfer) cut(t *testing.T) {
	t.Helper()
	for name, c := range map[string]net.Conn{"workload": x.workload, "gateway": x.gateway} {
		_, err := io.ReadAll(c)
		if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("%s: read ended with %v, want a failure", name, err)
		}
	}
}

// Killing the pipe during a transfer cuts the relay's side. A new pipe removes
// the socket that is left, and serves again.
func TestPipeKilledDuringTransfer(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("", "p") //nolint:usetesting // t.TempDir is too long for a socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")

	serverTLS, clientTLS := testCertificate(t)
	inner, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := relay.NewListener(inner, serverTLS)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	served, relayed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(served)
		_ = gateway.Serve(ctx)
	}()

	document, err := bootstrap.PipeConfig{Socket: socket, Address: inner.Addr().String(), ShutdownTimeoutMillis: 50}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, bootstrap.PipeConfigFile), document, 0o600); err != nil {
		t.Fatal(err)
	}
	argv := []string{hostBinary(t), "pipe", "--config", configDir}

	listening := make(chan string, 1)
	go func() {
		defer close(relayed)
		_ = relay.Run(ctx, relay.ClientConfig{
			Listen: netip.MustParseAddr("127.0.0.1"), Ports: []uint16{443}, Gateway: "gateway.example.com:7443",
			TLS:   clientTLS,
			Token: func(context.Context) (string, error) { return "t", nil },
			Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
			ListenStream: func(ctx context.Context, network, _ string) (net.Listener, error) {
				l, err := (&net.ListenConfig{}).Listen(ctx, network, "127.0.0.1:0")
				if err == nil {
					listening <- l.Addr().String()
				}
				return l, err
			},
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-served
		<-relayed
	})
	var address string
	select {
	case address = <-listening:
	case <-relayed:
		t.Fatal("the relay does not run")
	}

	first := start(t, argv, true)
	x := beginTransfer(t, address, gateway)
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	x.cut(t)
	_ = first.Wait()
	if _, err := os.Lstat(socket); err != nil {
		t.Fatalf("a killed pipe leaves its socket: %v", err)
	}

	second := start(t, argv, true)
	y := beginTransfer(t, address, gateway)
	// A signal stops it in order; the shutdown timeout cuts what stays open.
	if err := second.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	y.cut(t)
	if err := second.Wait(); err != nil {
		t.Errorf("after SIGTERM: %v", err)
	}
	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket is left: %v", err)
	}
}
