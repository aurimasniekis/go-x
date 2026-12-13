package httpserver_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/aurimasniekis/go-x/httpserver"
)

// examplePair returns a PEM certificate and key for the common name cn.
func examplePair(cn string) (certPEM, keyPEM []byte) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	keyDER, _ := x509.MarshalECPrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

// A CertReloader serves a certificate and key from files and picks up new
// ones without a restart. Put its TLSConfig in Config.TLS; handshakes
// re-read the files when their size or modification time changed, and
// Reload forces a re-read (for example from a SIGHUP handler). A pair that
// fails to load never replaces the certificate in use.
func ExampleCertReloader() {
	dir, err := os.MkdirTemp("", "certs")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certPEM, keyPEM := examplePair("first")
	_ = os.WriteFile(certFile, certPEM, 0o600)
	_ = os.WriteFile(keyFile, keyPEM, 0o600)

	r, err := httpserver.NewCertReloader(certFile, keyFile)
	if err != nil {
		fmt.Println(err)
		return
	}
	// Hand the config to a server; a Group serves it with TLS.
	srv := httpserver.New(http.NotFoundHandler(), httpserver.Config{Addr: ":8443", TLS: r.TLSConfig()})
	fmt.Println("tls:", srv.TLSConfig != nil)

	commonName := func() string {
		c, _ := r.GetCertificate(nil)
		leaf, _ := x509.ParseCertificate(c.Certificate[0])
		return leaf.Subject.CommonName
	}
	fmt.Println(commonName())

	// The certificate tool renews the files; Reload applies them now.
	certPEM, keyPEM = examplePair("second")
	_ = os.WriteFile(certFile, certPEM, 0o600)
	_ = os.WriteFile(keyFile, keyPEM, 0o600)
	fmt.Println(r.Reload(), commonName())

	// A broken file is an error, and the old certificate stays.
	_ = os.WriteFile(certFile, []byte("garbage"), 0o600)
	fmt.Println(r.Reload() != nil, commonName())
	// Output:
	// tls: true
	// first
	// <nil> second
	// true second
}
