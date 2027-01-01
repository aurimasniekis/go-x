package trust_test

import (
	"bytes"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/pki/trust"
)

func TestParsePEMRefusesPrivateKeys(t *testing.T) {
	t.Parallel()
	cert := newBundle(t, newCA(t, "a", far).cert).PEM()
	tests := map[string][]byte{
		"pkcs8":       keyPEM(t, "PRIVATE KEY"),
		"rsa":         keyPEM(t, "RSA PRIVATE KEY"),
		"ec":          keyPEM(t, "EC PRIVATE KEY"),
		"encrypted":   keyPEM(t, "ENCRYPTED PRIVATE KEY"),
		"openssh":     keyPEM(t, "OPENSSH PRIVATE KEY"),
		"unfinished":  []byte("-----BEGIN PRIVATE KEY-----\nAAAA\n"),
		"mid line":    []byte("key: -----BEGIN PRIVATE KEY-----"),
		"after a BOM": slices.Concat([]byte{0xef, 0xbb, 0xbf}, keyPEM(t, "PRIVATE KEY")),
	}
	for name, key := range tests {
		for order, input := range map[string][]byte{
			"before": slices.Concat(key, []byte("\n"), cert),
			"after":  slices.Concat(cert, key),
		} {
			t.Run(name+" "+order, func(t *testing.T) {
				t.Parallel()
				b, err := trust.ParsePEM(input)
				if !errors.Is(err, trust.ErrPrivateKey) || b.Len() != 0 {
					t.Fatalf("ParsePEM = %d certificates, %v; want ErrPrivateKey", b.Len(), err)
				}
			})
		}
	}
}

func TestParsePEM(t *testing.T) {
	t.Parallel()
	one := newBundle(t, newCA(t, "a", far).cert).PEM()
	two := newBundle(t, newCA(t, "b", far).cert).PEM()
	other := pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: []byte{1}})
	garbage := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1, 2, 3}})
	tests := []struct {
		name  string
		input []byte
		want  int
		err   error
	}{
		{name: "two with comments", input: slices.Concat([]byte("# a\n"), one, []byte("\n# b\n"), two), want: 2},
		{name: "byte order mark", input: slices.Concat([]byte{0xef, 0xbb, 0xbf}, one, two), want: 2},
		{name: "windows line ends", input: bytes.ReplaceAll(one, []byte("\n"), []byte("\r\n")), want: 1},
		{name: "same twice", input: slices.Concat(one, one), want: 1},
		{name: "empty", input: nil, err: trust.ErrNoCertificates},
		{name: "text", input: []byte("hello"), err: trust.ErrNoCertificates},
		{name: "other block", input: slices.Concat(one, other), err: trust.ErrInvalidCertificate},
		{name: "bad certificate", input: slices.Concat(one, garbage), err: trust.ErrInvalidCertificate},
		{name: "broken block first", input: slices.Concat([]byte("-----BEGIN CERTIFICATE-----\n!!\n"), one), err: trust.ErrInvalidCertificate},
		{name: "broken block last", input: slices.Concat(one, []byte("-----BEGIN CERTIFICATE-----\nAAAA\n")), err: trust.ErrInvalidCertificate},
		{name: "indented block after a good one", input: slices.Concat(one, []byte("  "), two), err: trust.ErrInvalidCertificate},
		{name: "joined blocks", input: slices.Concat(bytes.TrimSuffix(one, []byte("\n")), two), err: trust.ErrInvalidCertificate},
		{name: "not a CA", input: slices.Concat(one, leafPEM(t)), err: trust.ErrInvalidCertificate},
		{name: "too large", input: make([]byte, trust.MaxBundleBytes+1), err: trust.ErrTooLarge},
		{name: "too many", input: bytes.Repeat(one, trust.MaxCertificates+1), err: trust.ErrTooLarge},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := trust.ParsePEM(tc.input)
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if b.Len() != tc.want || b.Skipped() != 0 {
				t.Fatalf("Len, Skipped = %d, %d; want %d, 0", b.Len(), b.Skipped(), tc.want)
			}
		})
	}
}

func TestDuplicatesAreKeptOnceAndOrderDoesNotMatter(t *testing.T) {
	t.Parallel()
	a, b := newCA(t, "a", far).cert, newCA(t, "b", far).cert
	ab := newBundle(t, a, b, a)
	ba := newBundle(t, b).With(newBundle(t, a)).With(newBundle(t, b))
	if ab.Len() != 2 || ba.Len() != 2 {
		t.Fatalf("Len = %d and %d, want 2", ab.Len(), ba.Len())
	}
	if ab.Digest() != ba.Digest() || !bytes.Equal(ab.PEM(), ba.PEM()) {
		t.Fatal("the same set gives different output")
	}
	if ab.Digest() == newBundle(t, a).Digest() {
		t.Fatal("different sets give the same digest")
	}
}

func TestExpiredRootsAreKeptAndListed(t *testing.T) {
	t.Parallel()
	end := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	old, current := newCA(t, "old", end).cert, newCA(t, "current", far).cert
	parsed, err := trust.ParsePEM(newBundle(t, old, current).PEM())
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Len() != 2 {
		t.Fatalf("Len = %d, want 2", parsed.Len())
	}
	expired := parsed.Expired(end.Add(time.Second))
	if len(expired) != 1 || !expired[0].Equal(old) {
		t.Fatalf("Expired = %v, want the old root", expired)
	}
	if got := parsed.Expired(end); len(got) != 0 {
		t.Fatalf("Expired at the last valid second = %d certificates, want 0", len(got))
	}
}

func TestBundleIsImmutable(t *testing.T) {
	t.Parallel()
	root := newCA(t, "a", far).cert
	copied := *root
	copied.Raw = slices.Clone(root.Raw)
	b := newBundle(t, &copied)
	want := b.PEM()
	clear(copied.Raw)
	got := b.Certificates()[0]
	clear(got.Raw)
	if !bytes.Equal(b.PEM(), want) || !b.Certificates()[0].Equal(root) {
		t.Fatal("the bundle changed with its input or output")
	}
}

func TestNewRefuses(t *testing.T) {
	t.Parallel()
	root := newCA(t, "a", far).cert
	for name, certs := range map[string][]*x509.Certificate{
		"nil":    {root, nil},
		"no DER": {{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := trust.New(certs...); !errors.Is(err, trust.ErrInvalidCertificate) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestNotACARefusedByName(t *testing.T) {
	t.Parallel()
	block, _ := pem.Decode(leafPEM(t))
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	_, errNew := trust.New(leaf)
	_, errParse := trust.ParsePEM(leafPEM(t))
	for _, err := range []error{errNew, errParse} {
		if !errors.Is(err, trust.ErrInvalidCertificate) || !strings.Contains(err.Error(), "CN=server.test") {
			t.Fatalf("error = %v", err)
		}
	}
}

func TestNewTooMany(t *testing.T) {
	t.Parallel()
	root := newCA(t, "a", far)
	certs := make([]*x509.Certificate, trust.MaxCertificates+1)
	for i := range certs {
		tmpl := *root.cert
		tmpl.SerialNumber = big.NewInt(int64(i + 2))
		der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &root.key.PublicKey, root.key)
		if err != nil {
			t.Fatal(err)
		}
		certs[i] = &x509.Certificate{Raw: der}
	}
	if _, err := trust.New(certs...); !errors.Is(err, trust.ErrTooLarge) {
		t.Fatalf("error = %v", err)
	}
	if b, err := trust.New(certs[1:]...); err != nil || b.Len() != trust.MaxCertificates {
		t.Fatalf("at the limit: %d, %v", b.Len(), err)
	}
}

func TestZeroBundle(t *testing.T) {
	t.Parallel()
	var b trust.Bundle
	if b.Len() != 0 || b.PEM() != nil || b.Digest() != "" || b.Certificates() != nil {
		t.Fatal("zero bundle is not empty")
	}
	if _, err := b.PKCS12(); !errors.Is(err, trust.ErrEmptyBundle) {
		t.Fatalf("PKCS12 error = %v", err)
	}
	if e, err := trust.New(); err != nil || e.Len() != 0 {
		t.Fatalf("New() = %d, %v", e.Len(), err)
	}
}

func FuzzParsePEM(f *testing.F) {
	root := newBundle(f, newCA(f, "a", far).cert).PEM()
	f.Add(root)
	f.Add(slices.Concat(root, []byte("-----BEGIN PRIVATE KEY-----\n")))
	f.Add([]byte("-----BEGIN CERTIFICATE-----\n"))
	f.Fuzz(func(t *testing.T, input []byte) {
		b, err := trust.ParsePEM(input)
		if err != nil {
			if b.Len() != 0 {
				t.Fatal("certificates with an error")
			}
			return
		}
		again, err := trust.ParsePEM(b.PEM())
		if err != nil || again.Digest() != b.Digest() {
			t.Fatalf("its own output is not read back: %v", err)
		}
		if strings.Contains(string(b.PEM()), "PRIVATE") {
			t.Fatal("output names a private key")
		}
	})
}

func BenchmarkParsePEM(b *testing.B) {
	var certs []*x509.Certificate
	for range 150 {
		certs = append(certs, newCA(b, "root", far).cert)
	}
	input := newBundle(b, certs...).PEM()
	for b.Loop() {
		if _, err := trust.ParsePEM(input); err != nil {
			b.Fatal(err)
		}
	}
}
