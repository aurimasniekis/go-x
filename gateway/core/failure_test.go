//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
	"github.com/aurimasniekis/go-x/netpolicy"
)

// captureHello returns the records a client of this configuration starts with.
func captureHello(tb testing.TB, config *tls.Config) []byte {
	tb.Helper()
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = tls.Client(client, config).Handshake() //nolint:noctx // the pipe is closed below
	}()
	header := make([]byte, 5)
	if _, err := io.ReadFull(server, header); err != nil {
		tb.Fatal(err)
	}
	hello := make([]byte, binary.BigEndian.Uint16(header[3:]))
	if _, err := io.ReadFull(server, hello); err != nil {
		tb.Fatal(err)
	}
	_ = server.Close()
	<-done
	return slices.Concat(header, hello)
}

func helloFor(tb testing.TB, name string) []byte {
	tb.Helper()
	return captureHello(tb, &tls.Config{ServerName: name, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) //nolint:gosec // only the hello is used
}

// captureECHHello is a hello that has an encrypted_client_hello extension and
// names public in the clear.
func captureECHHello(t *testing.T, public string) []byte {
	t.Helper()
	return captureHello(t, &tls.Config{
		ServerName: "hidden.example.com", InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, //nolint:gosec // only the hello is used
		EncryptedClientHelloConfigList: echList(t, public),
	})
}

// echList is an ECHConfigList whose outer name is public, as a real server
// publishes one (RFC 9849).
func echList(t *testing.T, public string) []byte {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	vector := func(b []byte) []byte { return append(binary.BigEndian.AppendUint16(nil, uint16(len(b))), b...) }
	contents := []byte{1, 0x00, 0x20} // config id, DHKEM(X25519)
	contents = append(contents, vector(key.PublicKey().Bytes())...)
	contents = append(contents, vector([]byte{0, 1, 0, 1})...) // HKDF-SHA256, AES-128-GCM
	contents = append(contents, 64, byte(len(public)))
	contents = append(contents, public...)
	contents = append(contents, 0, 0) // no extensions
	return vector(append([]byte{0xfe, 0x0d}, vector(contents)...))
}

// hang is a Decider that answers only when its context ends.
func hang(ctx context.Context, _ gateway.Operation, _ bool) (gateway.Verdict, error) {
	<-ctx.Done()
	return gateway.Verdict{}, ctx.Err()
}

type failingCertificates struct{}

func (failingCertificates) Certificate(context.Context, string, string) (*tls.Certificate, error) {
	return nil, errors.New("the authority is revoked")
}

func (failingSink) Write(context.Context, audit.Event) error { return errors.New("down") }

type failingSink struct{}

// passthrough allows everything and asks for a tunnel, which is the most a
// failure could give away.
func passthrough(_ context.Context, _ gateway.Operation, _ bool) (gateway.Verdict, error) {
	return gateway.Verdict{Allow: true, Passthrough: true}, nil
}

// Every row of "failure never opens passthrough": a failed connection opens
// no connection to the upstream.
func TestFailureNeverOpensPassthrough(t *testing.T) {
	t.Parallel()
	name := gatewaytest.Host
	write := func(t *testing.T, c net.Conn, b []byte) {
		t.Helper()
		// The gateway may have closed already, which is what is tested.
		_, _ = c.Write(b)
	}
	// ends waits until the gateway has closed the connection.
	ends := func(c net.Conn) { _, _ = io.Copy(io.Discard, c) }
	handshake := func(config func(*env) *tls.Config) func(*testing.T, *env, *transparent) {
		return func(t *testing.T, e *env, s *transparent) {
			t.Helper()
			if _, err := s.tlsTo(t, config(e)); err == nil {
				t.Error("the handshake succeeded")
			}
		}
	}
	good := func(e *env) *tls.Config { return e.caConfig(name) }

	tests := []struct {
		row     string
		opts    []gateway.Option
		decide  gateway.DeciderFunc
		code    string // of the summary; "" when the client is the one that fails
		connect func(*testing.T, *env, *transparent)
	}{
		{
			row: "no server name", decide: passthrough, code: "no_server_name",
			connect: handshake(func(*env) *tls.Config {
				return &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12} //nolint:gosec // no name to verify
			}),
		},
		{
			row: "server name that is an address", decide: passthrough, code: "no_server_name",
			connect: handshake(func(*env) *tls.Config {
				return &tls.Config{ServerName: "127.0.0.1", InsecureSkipVerify: true, MinVersion: tls.VersionTLS12} //nolint:gosec // as above
			}),
		},
		{
			row: "certificate provider fails", code: "inspection_unavailable",
			opts: []gateway.Option{gateway.WithCertificates(failingCertificates{})}, connect: handshake(good),
		},
		{
			row: "client does not trust the authority", code: "",
			connect: handshake(func(*env) *tls.Config {
				return &tls.Config{ServerName: name, RootCAs: x509.NewCertPool(), MinVersion: tls.VersionTLS12}
			}),
		},
		{
			row: "client aborts in the handshake", decide: passthrough, code: "bad_client_hello",
			connect: func(t *testing.T, _ *env, s *transparent) {
				t.Helper()
				c := s.dial(t)
				write(t, c, helloFor(t, name)[:40])
				_ = c.Close()
			},
		},
		{
			row: "client aborts after the hello", code: "",
			connect: func(t *testing.T, _ *env, s *transparent) {
				t.Helper()
				c := s.dial(t)
				write(t, c, helloFor(t, name))
				_ = c.Close()
			},
		},
		{
			row: "ClientHello too slow", decide: passthrough, code: "bad_client_hello",
			opts: []gateway.Option{gateway.WithReadHeaderTimeout(100 * time.Millisecond)},
			connect: func(t *testing.T, _ *env, s *transparent) {
				t.Helper()
				c := s.dial(t)
				write(t, c, helloFor(t, name)[:40])
				ends(c)
			},
		},
		{
			row: "ClientHello too large", decide: passthrough, code: "bad_client_hello",
			connect: func(t *testing.T, _ *env, s *transparent) {
				t.Helper()
				c := s.dial(t)
				// A handshake message that says it has more than 64 KiB.
				record := append([]byte{22, 3, 1, 0x40, 0x00, 1, 0x01, 0x10, 0x00}, make([]byte, 1<<14-4)...)
				for range 6 {
					write(t, c, record)
					record = append([]byte{22, 3, 1, 0x40, 0x00}, make([]byte, 1<<14)...)
				}
				ends(c)
			},
		},
		{
			row: "ClientHello cut into single bytes and left unfinished", decide: passthrough, code: "bad_client_hello",
			connect: func(t *testing.T, _ *env, s *transparent) {
				t.Helper()
				c := s.dial(t)
				hello := helloFor(t, name)
				for i := range len(hello) - 1 {
					write(t, c, hello[i:i+1])
				}
				tcp, ok := c.(*net.TCPConn)
				if !ok {
					t.Fatalf("a %T", c)
				}
				_ = tcp.CloseWrite()
				ends(c)
			},
		},
		{
			row: "not TLS on a TLS port", decide: passthrough, code: "bad_client_hello",
			connect: func(t *testing.T, _ *env, s *transparent) {
				t.Helper()
				c := s.dial(t)
				write(t, c, []byte("SSH-2.0-client\r\n"))
				ends(c)
			},
		},
		{row: "decider error", code: "decision_unavailable", connect: handshake(good), decide: func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
			return gateway.Verdict{Allow: true, Passthrough: true}, errors.New("stale policy")
		}},
		{
			row: "decider timeout", code: "decision_unavailable", decide: hang, connect: handshake(good),
			// The limit is also that of the authentication before it.
			opts: []gateway.Option{gateway.WithDecideTimeout(time.Second)},
		},
		{row: "decider panic", code: "decision_unavailable", connect: handshake(good), decide: func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
			panic("boom")
		}},
		{row: "verdict of an older policy", code: "denied", connect: handshake(good), decide: nil},
		{
			row: "passthrough without an exception", code: "", decide: passthrough,
			connect: func(t *testing.T, e *env, s *transparent) {
				t.Helper()
				// It is inspected instead, and the client sends nothing.
				c, err := s.tlsTo(t, e.caConfig(name))
				if err != nil {
					t.Fatalf("handshake: %v", err)
				}
				_ = c.Close()
			},
		},
		{
			row: "passthrough with a credential", code: "tunnel_unsupported", connect: handshake(good),
			opts: []gateway.Option{gateway.WithTLSMode(gateway.TLSSelective)},
			decide: func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
				return gateway.Verdict{Allow: true, Passthrough: true, Credential: "c"}, nil
			},
		},
		{
			row: "passthrough with an inspection demand", code: "tunnel_unsupported", connect: handshake(good),
			opts: []gateway.Option{gateway.WithTLSMode(gateway.TLSSelective)},
			decide: func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
				return gateway.Verdict{Allow: true, Passthrough: true, MaxBody: 1}, nil
			},
		},
		{
			row: "encrypted ClientHello on a passthrough host", code: "encrypted_client_hello", decide: passthrough,
			opts: []gateway.Option{gateway.WithTLSMode(gateway.TLSSelective)},
			connect: handshake(func(e *env) *tls.Config {
				return &tls.Config{
					ServerName: "hidden.example.com", RootCAs: e.server.Pool(), MinVersion: tls.VersionTLS13,
					EncryptedClientHelloConfigList: echList(t, name),
				}
			}),
		},
		{
			row: "required audit record fails", code: "audit_unavailable", connect: handshake(good),
			opts: []gateway.Option{gateway.WithTLSMode(gateway.TLSSelective), gateway.WithAudit(audit.New(failingSink{}))},
			decide: func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
				return gateway.Verdict{Allow: true, Passthrough: true, AuditRequired: true}, nil
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.row, func(t *testing.T) {
			t.Parallel()
			up := newCounter(t)
			e := transparentEnv(t, tt.opts...)
			switch {
			case tt.decide != nil:
				e.decider.Set(tt.decide)
			case tt.row == "verdict of an older policy":
				// The policy changes while it is asked; the new one refuses.
				e.decider.Set(func(_ context.Context, _ gateway.Operation, first bool) (gateway.Verdict, error) {
					if first {
						e.gateway.Invalidate()
						return gateway.Verdict{Allow: true, Passthrough: true}, nil
					}
					return gateway.Verdict{}, nil
				})
			}
			s := serve(t, e.gateway, up.port(t), on(up.port(t), gateway.ServiceTLS))
			tt.connect(t, e, s)
			if got := e.next(); tt.code != "" && got.Code != tt.code {
				t.Errorf("code %q, want %q", got.Code, tt.code)
			}
			if n := up.connections(t); n != 0 {
				t.Errorf("%d upstream connections", n)
			}
		})
	}
}

// The same client, with a hello in one byte at a time, is served once the
// hello is complete, and only then is the upstream contacted.
func TestClientHelloInSingleBytes(t *testing.T) {
	t.Parallel()
	up := newCounter(t)
	e := transparentEnv(t, gateway.WithTLSMode(gateway.TLSSelective))
	e.decider.Set(passthrough)
	s := serve(t, e.gateway, up.port(t), on(up.port(t), gateway.ServiceTLS))
	c := s.dial(t)
	hello := helloFor(t, gatewaytest.Host)
	for i := range len(hello) - 1 {
		if _, err := c.Write(hello[i : i+1]); err != nil {
			t.Fatal(err)
		}
	}
	if n := up.connections(t); n != 0 {
		t.Fatalf("%d upstream connections before the hello was complete", n)
	}
	if _, err := c.Write(hello[len(hello)-1:]); err != nil {
		t.Fatal(err)
	}
	// The tunnel carries the very bytes the client sent.
	echoed := make([]byte, len(hello))
	if _, err := io.ReadFull(c, echoed); err != nil || !bytes.Equal(echoed, hello) {
		t.Fatalf("echoed %d bytes, %v", len(echoed), err)
	}
	if n := up.connections(t); n != 1 {
		t.Errorf("%d upstream connections", n)
	}
}

// A tunnel shows the upstream the client's own TLS, and an encrypted
// ClientHello passes only when that is asked for.
func TestTransparentPassthrough(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		opts []gateway.Option
		ech  bool
	}{
		"plain hello":     {},
		"opaque accepted": {opts: []gateway.Option{gateway.WithOpaqueHello()}, ech: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := transparentEnv(t, append(tt.opts, gateway.WithTLSMode(gateway.TLSSelective))...)
			e.decider.Set(passthrough)
			port := portOf(t, e.server.TLSAddr())
			s := serve(t, e.gateway, port, on(port, gateway.ServiceTLS))
			config := &tls.Config{RootCAs: e.server.Pool(), ServerName: gatewaytest.Host, MinVersion: tls.VersionTLS13}
			if tt.ech {
				// The upstream has no ECH key, so the client gets as far
				// as being told so by the upstream's own answer.
				config.EncryptedClientHelloConfigList = echList(t, gatewaytest.Host)
				_, err := s.tlsTo(t, config)
				if _, ok := errors.AsType[*tls.ECHRejectionError](err); !ok {
					t.Fatalf("handshake: %v", err)
				}
				return
			}
			resp, body := get(t, s.client(t, config), e.server.URL("/x"))
			if resp.StatusCode != http.StatusOK || body != "ok" {
				t.Fatalf("got %d %q", resp.StatusCode, body)
			}
			if calls := e.decider.Calls(); len(calls) != 1 {
				t.Errorf("%d decisions", len(calls))
			}
		})
	}
}

// An upstream whose certificate does not verify gets a connection and no
// request, and a Host that is not the server name gets nothing at all.
func TestUpstreamAfterInspection(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		host    string
		expired bool
		trusted bool
	}{
		"unknown authority": {host: gatewaytest.Host},
		"expired":           {host: gatewaytest.Host, expired: true, trusted: true},
		"another name":      {host: "somewhere-else.example.com", trusted: true},
	} {
		t.Run("certificate/"+name, func(t *testing.T) {
			t.Parallel()
			root, certificate := issue(t, tt.host, tt.expired)
			var opts []gateway.Option
			if tt.trusted {
				opts = append(opts, gateway.WithNetPolicy(netpolicy.Policy{
					AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
					ExtraRoots:    []*x509.Certificate{root},
				}))
			}
			e := transparentEnv(t, opts...)
			var accepted atomic.Int32
			l := listen(t)
			requests := make(chan struct{}, 10)
			srv := &http.Server{
				Handler:           http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests <- struct{}{} }),
				TLSConfig:         &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12},
				ConnState:         func(_ net.Conn, s http.ConnState) { countNew(&accepted, s) },
				ReadHeaderTimeout: time.Second,
				ErrorLog:          log.New(io.Discard, "", 0),
			}
			var served sync.WaitGroup
			served.Go(func() { _ = srv.ServeTLS(l, "", "") })
			t.Cleanup(func() {
				_ = srv.Close()
				served.Wait()
			})
			port := portOf(t, l.Addr().String())
			s := serve(t, e.gateway, port, on(port, gateway.ServiceTLS))
			url := "https://" + net.JoinHostPort(gatewaytest.Host, portText(port)) + "/x"
			resp, body := get(t, s.client(t, e.caConfig(gatewaytest.Host)), url)
			wantRefusal(t, resp, body, http.StatusBadGateway, "upstream_error")
			if accepted.Load() != 1 || len(requests) != 0 {
				t.Errorf("%d connections, %d requests", accepted.Load(), len(requests))
			}
		})
	}
	t.Run("host header", func(t *testing.T) {
		t.Parallel()
		up := newCounter(t)
		e := transparentEnv(t)
		s := serve(t, e.gateway, up.port(t), on(up.port(t), gateway.ServiceTLS))
		c, err := s.tlsTo(t, e.caConfig(gatewaytest.Host))
		if err != nil {
			t.Fatal(err)
		}
		resp, body := send(t, c, "GET /x HTTP/1.1\r\nHost: "+gatewaytest.OtherHost+"\r\n\r\n")
		wantRefusal(t, resp, body, http.StatusMisdirectedRequest, "misdirected")
		if n := up.connections(t); n != 0 {
			t.Errorf("%d upstream connections", n)
		}
	})
}

func countNew(n *atomic.Int32, s http.ConnState) {
	if s == http.StateNew {
		n.Add(1)
	}
}

// A name that resolves to a listener of the gateway itself is not dialed.
func TestNeverDialsItsOwnListeners(t *testing.T) {
	t.Parallel()
	for name, plan := range map[string]func(port uint16) gateway.Transparent{
		"inspected": func(p uint16) gateway.Transparent { return on(p, gateway.ServiceTLS) },
		"tunnel":    func(p uint16) gateway.Transparent { return on(p, gateway.ServiceTLS) },
		"http":      func(p uint16) gateway.Transparent { return on(p, gateway.ServiceHTTP) },
		"forward": func(p uint16) gateway.Transparent {
			return gateway.Transparent{Forwards: map[uint16]string{p: net.JoinHostPort(gatewaytest.Host, portText(p))}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var opts []gateway.Option
			if name == "tunnel" {
				opts = append(opts, gateway.WithTLSMode(gateway.TLSSelective))
			}
			if name == "forward" {
				opts = append(opts, gateway.WithTLSMode(gateway.TLSSelective))
			}
			e := transparentEnv(t, opts...)
			if name == "tunnel" || name == "forward" {
				e.decider.Set(passthrough)
			}
			l := &portListener{Listener: listen(t)}
			l.port = portOf(t, l.Addr().String())
			ctx, cancel := context.WithCancel(context.Background())
			served := make(chan error, 1)
			go func() { served <- e.gateway.ServeTransparent(ctx, l, plan(l.port)) }()
			t.Cleanup(func() {
				cancel()
				if err := <-served; !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			})
			s := &transparent{l: l, addr: l.Addr().String()}
			url := "://" + net.JoinHostPort(gatewaytest.Host, portText(l.port)) + "/x"
			switch name {
			case "inspected":
				resp, body := get(t, s.client(t, e.caConfig(gatewaytest.Host)), "https"+url)
				wantRefusal(t, resp, body, http.StatusForbidden, "address_blocked")
			case "http":
				resp, body := get(t, s.client(t, nil), "http"+url)
				wantRefusal(t, resp, body, http.StatusForbidden, "address_blocked")
			default:
				c := s.dial(t)
				if name == "tunnel" {
					_, _ = c.Write(helloFor(t, gatewaytest.Host))
				}
				_, _ = io.Copy(io.Discard, c)
				if got := e.ended(gateway.ProtocolConnect); got.Code != "address_blocked" {
					t.Errorf("code %q", got.Code)
				}
			}
			if n := l.accepted.Load(); n != 1 {
				t.Errorf("%d connections: the gateway reached itself", n)
			}
		})
	}
}

// issue returns a certificate for host and the root that signed it.
func issue(t *testing.T, host string, expired bool) (*x509.Certificate, tls.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "upstream root"},
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	sign := func(c *x509.Certificate, parent *x509.Certificate) []byte {
		der, err := x509.CreateCertificate(rand.Reader, c, parent, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	root, err := x509.ParseCertificate(sign(template, template))
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), DNSNames: []string{host},
		NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if expired {
		leaf.NotAfter = time.Now().Add(-time.Hour)
	}
	return root, tls.Certificate{Certificate: [][]byte{sign(leaf, root)}, PrivateKey: key}
}
