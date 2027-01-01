package ca_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"time"

	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

// handshake connects a client that trusts root to a server with the given
// configuration, in memory.
func handshake(server *tls.Config, root *x509.Certificate, host string) error {
	roots := x509.NewCertPool()
	roots.AddCert(root)
	c, s := net.Pipe()
	defer func() { _ = c.Close() }()
	done := make(chan error, 1)
	go func() {
		defer func() { _ = s.Close() }()
		done <- tls.Server(s, server).HandshakeContext(context.Background())
	}()
	client := tls.Client(c, &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, ServerName: host})
	if err := client.HandshakeContext(context.Background()); err != nil {
		return err
	}
	// The client is done first in TLS 1.3; read what the server still sends.
	go func() { _, _ = client.Read(make([]byte, 1)) }()
	return <-done
}

// A managed CA for a TLS server: create it once, then let the server ask for
// the certificate of the name each client wants.
func Example() {
	ctx := context.Background()
	// Use NewDir for a CA that survives a restart, and keyring's Sealer.
	m, err := ca.New(ca.NewMemory(), catest.NewSealer())
	if err != nil {
		fmt.Println(err)
		return
	}
	g, err := m.Create(ctx, "internal", ca.Spec{PermittedDNS: []string{"internal.test"}})
	if err != nil {
		fmt.Println(err)
		return
	}

	server := &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			return m.Certificate(hello.Context(), "internal", hello.ServerName)
		},
	}

	// Clients trust the roots; here there is one.
	fmt.Println("api:", handshake(server, g.Root, "api.internal.test"))
	_, err = m.Certificate(ctx, "internal", "example.com")
	fmt.Println("outside the constraints refused:", err != nil)
	// Output:
	// api: <nil>
	// outside the constraints refused: true
}

// Adopting an intermediate: the root stays with its owner, who hands over the
// issuer certificate and its key (here from a test CA).
func ExampleManager_Adopt() {
	ctx := context.Background()
	theirs, err := catest.NewSigner(time.Now())
	if err != nil {
		fmt.Println(err)
		return
	}
	m, err := ca.New(ca.NewMemory(), catest.NewSealer())
	if err != nil {
		fmt.Println(err)
		return
	}
	g, err := m.Adopt(ctx, "corp", ca.External{
		Root:  theirs.Root,
		Chain: []*x509.Certificate{theirs.Issuer},
		Key:   theirs.IssuerKey, // or Signer, to sign in another process
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	cert, err := m.Certificate(ctx, "corp", "api.corp.test")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(g.State, "external:", g.External)
	fmt.Println("signed by:", cert.Leaf.Issuer.CommonName)
	// Output:
	// active external: true
	// signed by: catest external issuer
}

// Root rotation: announce the new root, distribute it, activate it, and retire
// the old one once nothing depends on it. Clients that only know the old root
// keep working through the cross certificate.
func ExampleManager_Announce() {
	ctx := context.Background()
	now := time.Now()
	m, err := ca.New(ca.NewMemory(), catest.NewSealer(),
		ca.WithClock(func() time.Time { return now }),
		ca.WithRetireCheck(func(context.Context, string, int64, time.Time) error {
			return nil // nil once no client older than the announcement runs
		}))
	if err != nil {
		fmt.Println(err)
		return
	}
	old, err := m.Create(ctx, "dev", ca.Spec{})
	if err != nil {
		fmt.Println(err)
		return
	}
	server := &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			return m.Certificate(hello.Context(), "dev", hello.ServerName)
		},
		Time: func() time.Time { return now },
	}
	bundle := func() int {
		roots, _, err := m.Roots(ctx, "dev")
		if err != nil {
			fmt.Println(err)
		}
		return len(roots)
	}

	next, err := m.Announce(ctx, "dev", ca.Spec{})
	fmt.Println("announced:", err, "roots:", bundle())

	now = now.Add(ca.DefaultMinAnnounce)
	fmt.Println("activated:", m.Activate(ctx, "dev", next.Number))
	fmt.Println("client with the old root:", handshake(server, old.Root, "a.test"))
	fmt.Println("client with the new root:", handshake(server, next.Root, "a.test"))

	now = now.Add(ca.DefaultLeafLifetime + time.Hour)
	fmt.Println("retired:", m.Retire(ctx, "dev", old.Number), "roots:", bundle())
	// Output:
	// announced: <nil> roots: 2
	// activated: <nil>
	// client with the old root: <nil>
	// client with the new root: <nil>
	// retired: <nil> roots: 1
}
