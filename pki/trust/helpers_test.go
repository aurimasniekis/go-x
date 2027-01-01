package trust_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/pki/trust"
)

// ca is a throwaway certificate authority.
type ca struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newCA(tb testing.TB, name string, notAfter time.Time) ca {
	tb.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:              notAfter,
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		tb.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		tb.Fatal(err)
	}
	return ca{cert: cert, key: key}
}

var far = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

func newBundle(tb testing.TB, certs ...*x509.Certificate) trust.Bundle {
	tb.Helper()
	b, err := trust.New(certs...)
	if err != nil {
		tb.Fatal(err)
	}
	return b
}

// leafPEM is a server certificate, which is not a CA.
func leafPEM(tb testing.TB) []byte {
	tb.Helper()
	root := newCA(tb, "leaf issuer", far)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber:          big.NewInt(2),
		Subject:               pkix.Name{CommonName: "server.test"},
		NotBefore:             time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:              far,
		BasicConstraintsValid: true,
	}, root.cert, &root.key.PublicKey, root.key)
	if err != nil {
		tb.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// tempDir is a directory that everybody can read, as Write wants it.
func tempDir(tb testing.TB) string {
	tb.Helper()
	dir := tb.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // a test directory
		tb.Fatal(err)
	}
	return dir
}

// keyPEM is a private key block of the given type around a real key.
func keyPEM(tb testing.TB, blockType string) []byte {
	tb.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(newCA(tb, "key", far).key)
	if err != nil {
		tb.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
}

func readFile(tb testing.TB, name string) []byte {
	tb.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		tb.Fatal(err)
	}
	return b
}
