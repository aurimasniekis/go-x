package httpserver_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/httpserver"
)

// writePair writes a self-signed certificate with the given common name and
// its key to dir, returning the file names. mod is applied to both files so
// that a replacement is always seen as a change.
func writePair(t *testing.T, dir, cn string, mod time.Time) (certFile, keyFile string) {
	t.Helper()
	certPEM, keyPEM := makePair(t, cn)
	certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	putFile(t, certFile, certPEM, mod)
	putFile(t, keyFile, keyPEM, mod)
	return certFile, keyFile
}

func putFile(t *testing.T, name string, data []byte, mod time.Time) {
	t.Helper()
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(name, mod, mod); err != nil {
		t.Fatal(err)
	}
}

func makePair(t *testing.T, cn string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Unix(0, 0),
		NotAfter:     time.Unix(1<<35, 0),
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

// cnOf returns the common name of the leaf certificate served for a handshake.
func cnOf(t *testing.T, r *httpserver.CertReloader) string {
	t.Helper()
	c, err := r.GetCertificate(nil)
	if err != nil || c == nil {
		t.Fatalf("GetCertificate = %v, %v", c, err)
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return leaf.Subject.CommonName
}

var epoch = time.Unix(1_700_000_000, 0)

func TestCertReloaderReplace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certFile, keyFile := writePair(t, dir, "one", epoch)
	var errs []error
	r, err := httpserver.NewCertReloader(certFile, keyFile,
		httpserver.WithCertLogger(slog.New(slog.DiscardHandler)),
		httpserver.WithCertErrorFunc(func(err error) { errs = append(errs, err) }))
	if err != nil {
		t.Fatal(err)
	}
	if got := cnOf(t, r); got != "one" {
		t.Fatalf("initial = %q", got)
	}

	// Unchanged files keep the same certificate.
	c1, _ := r.GetCertificate(nil)
	c2, _ := r.GetCertificate(nil)
	if c1 != c2 {
		t.Error("unchanged files reloaded")
	}

	// A valid replacement is picked up on the next handshake.
	writePair(t, dir, "two", epoch.Add(time.Minute))
	if got := cnOf(t, r); got != "two" {
		t.Fatalf("after replace = %q", got)
	}

	// A broken replacement keeps the last good certificate, reported once.
	putFile(t, certFile, []byte("not pem"), epoch.Add(2*time.Minute))
	for range 3 {
		if got := cnOf(t, r); got != "two" {
			t.Fatalf("after broken = %q", got)
		}
	}
	if len(errs) != 1 {
		t.Fatalf("reported %d errors, want 1: %v", len(errs), errs)
	}

	// A fixed pair recovers.
	writePair(t, dir, "three", epoch.Add(3*time.Minute))
	if got := cnOf(t, r); got != "three" {
		t.Fatalf("after fix = %q", got)
	}

	// A removed file is a failure, not a crash.
	if err := os.Remove(keyFile); err != nil {
		t.Fatal(err)
	}
	if got := cnOf(t, r); got != "three" {
		t.Fatalf("after remove = %q", got)
	}
	if len(errs) != 2 {
		t.Fatalf("reported %d errors, want 2", len(errs))
	}
}

func TestCertReloaderReload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certFile, keyFile := writePair(t, dir, "one", epoch)
	r, err := httpserver.NewCertReloader(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	// Same mtime; the size may or may not match, so only Reload is certain
	// to see the replacement.
	writePair(t, dir, "two", epoch)
	if err := r.Reload(); err != nil {
		t.Fatal(err)
	}
	if got := cnOf(t, r); got != "two" {
		t.Fatalf("after Reload = %q", got)
	}
	putFile(t, keyFile, []byte("bad"), epoch)
	if err := r.Reload(); err == nil {
		t.Fatal("Reload of a broken pair returned nil")
	}
	if got := cnOf(t, r); got != "two" {
		t.Fatalf("after failed Reload = %q", got)
	}
}

func TestNewCertReloaderErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certFile, keyFile := writePair(t, dir, "x", epoch)
	badFile := filepath.Join(dir, "bad")
	putFile(t, badFile, []byte("bad"), epoch)
	tests := []struct {
		name       string
		cert, key  string
		opts       []httpserver.CertReloaderOption
		wantOption bool
	}{
		{name: "empty cert", cert: "", key: keyFile, wantOption: true},
		{name: "empty key", cert: certFile, key: "", wantOption: true},
		{name: "nil option", cert: certFile, key: keyFile, opts: []httpserver.CertReloaderOption{nil}, wantOption: true},
		{name: "nil error func", cert: certFile, key: keyFile, opts: []httpserver.CertReloaderOption{httpserver.WithCertErrorFunc(nil)}, wantOption: true},
		{name: "missing", cert: filepath.Join(dir, "none"), key: keyFile},
		{name: "malformed", cert: badFile, key: keyFile},
		{name: "mismatched key", cert: certFile, key: writeOther(t)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, err := httpserver.NewCertReloader(tt.cert, tt.key, tt.opts...)
			if err == nil || r != nil {
				t.Fatalf("got %v, %v; want an error", r, err)
			}
			if errors.Is(err, httpserver.ErrInvalidOption) != tt.wantOption {
				t.Errorf("ErrInvalidOption = %v, want %v (%v)", !tt.wantOption, tt.wantOption, err)
			}
		})
	}
}

func writeOther(t *testing.T) string {
	t.Helper()
	_, k := writePair(t, t.TempDir(), "other", epoch)
	return k
}

func TestCertReloaderServesTLS(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certFile, keyFile := writePair(t, dir, "one", epoch)
	r, err := httpserver.NewCertReloader(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", r.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_ = c.(*tls.Conn).HandshakeContext(t.Context()) //nolint:errcheck // test server: the client reports failures
			}()
		}
	}()
	peerCN := func() string {
		d := tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // test: self-signed
		nc, err := d.DialContext(t.Context(), "tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = nc.Close() }()
		tc, ok := nc.(*tls.Conn)
		if !ok {
			t.Fatal("not a TLS connection")
		}
		return tc.ConnectionState().PeerCertificates[0].Subject.CommonName
	}
	if got := peerCN(); got != "one" {
		t.Fatalf("served %q", got)
	}
	writePair(t, dir, "two", epoch.Add(time.Minute))
	if got := peerCN(); got != "two" {
		t.Fatalf("served %q after replace", got)
	}
	putFile(t, certFile, []byte("broken"), epoch.Add(2*time.Minute))
	if got := peerCN(); got != "two" {
		t.Fatalf("served %q after broken replace", got)
	}
}

func TestCertReloaderConcurrent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certFile, keyFile := writePair(t, dir, "gen0", epoch)
	var failures atomic.Int64
	r, err := httpserver.NewCertReloader(certFile, keyFile,
		httpserver.WithCertErrorFunc(func(error) { failures.Add(1) }))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				c, err := r.GetCertificate(nil)
				if err != nil || c == nil || len(c.Certificate) == 0 {
					t.Error("no certificate during reload")
					return
				}
			}
		})
	}
	wg.Go(func() {
		for i := range 20 {
			writePair(t, dir, "gen", epoch.Add(time.Duration(i+1)*time.Minute))
			_ = r.Reload()
		}
	})
	wg.Wait()
}
