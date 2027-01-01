package relay_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"net"
	"net/netip"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
)

// exampleTLS returns configurations that trust each other, for 127.0.0.1.
func exampleTLS() (server, client *tls.Config) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		panic(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(certificate)
	server = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	return server, &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots}
}

// exampleRelay runs a relay with one port until ctx ends, and returns the
// address a workload connects to.
func exampleRelay(ctx context.Context, gateway string, c *tls.Config, token string) string {
	address := make(chan string, 1)
	go func() {
		_ = relay.Run(ctx, relay.ClientConfig{
			Listen:  netip.MustParseAddr("127.0.0.1"),
			Ports:   []uint16{443},
			Gateway: gateway,
			TLS:     c,
			Token:   func(context.Context) (string, error) { return token, nil },
			ListenStream: func(ctx context.Context, network, _ string) (net.Listener, error) {
				l, err := (&net.ListenConfig{}).Listen(ctx, network, "127.0.0.1:0")
				if err == nil {
					address <- l.Addr().String()
				}
				return l, err
			},
		})
	}()
	return <-address
}
