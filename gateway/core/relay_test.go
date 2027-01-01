//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"syscall"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
	"github.com/aurimasniekis/go-x/network/relay"
)

// A workload behind network/relay: the relay says which port it connected to,
// its token says who it is, and a cut reaches it as a reset.
func TestBehindARelay(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithConnAuthenticator(gateway.ConnAuthenticatorFunc(
		func(_ context.Context, c net.Conn) (gateway.Identity, error) {
			stream, ok := c.(*relay.Conn)
			if !ok || stream.Token() != "lease-1" {
				return gateway.Identity{}, errors.New("unknown relay")
			}
			return gateway.Identity{ID: "workload-1"}, nil
		})))
	port := portOf(t, e.server.TLSAddr())

	address := behindRelay(t, e, port, on(port, gateway.ServiceTLS))

	s := &transparent{addr: address}
	c := s.client(t, &tls.Config{RootCAs: e.ca.Pool(), MinVersion: tls.VersionTLS12})
	resp, body := get(t, c, e.server.URL("/x"))
	if resp.StatusCode != http.StatusOK || body != "ok" {
		t.Fatalf("got %d %q", resp.StatusCode, body)
	}
	op := e.decider.Calls()[0].Operation
	if op.Identity.ID != "workload-1" || op.Port != port || op.Entry != gateway.EntryTransparent {
		t.Errorf("operation %+v", op)
	}

	c.CloseIdleConnections()
	stream := openStream(t, c, e.server.URL("/stream"))
	if n := e.gateway.Disconnect("workload-1"); n == 0 {
		t.Fatal("nothing was cut")
	}
	if _, err := io.ReadAll(stream); err == nil {
		t.Error("the cut response ended cleanly")
	}
}

// An opaque stream has no framing of its own: a reset is all that says that
// one the gateway cut is not complete.
func TestCutTunnelBehindARelayIsAReset(t *testing.T) {
	t.Parallel()
	echo := greeter(t)
	listed, err := gateway.HostList(echo.target())
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, gateway.WithTunnelExceptions(listed),
		gateway.WithConnAuthenticator(byAddress("workload-1")))
	e.decider.Set(allowTunnels)
	address := behindRelay(t, e, 5432, gateway.Transparent{Forwards: map[uint16]string{5432: echo.target()}})
	s := &transparent{addr: address}
	conn := s.dial(t)
	line := make([]byte, len("hello\n"))
	if _, err := io.ReadFull(conn, line); err != nil {
		t.Fatal(err)
	}
	e.gateway.Disconnect("workload-1")
	if _, err := io.Copy(io.Discard, conn); !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("the cut stream ended with %v", err)
	}
}

// behindRelay serves plan to relayed connections and returns where the relay
// listens. The relay says that every connection was to port.
func behindRelay(t *testing.T, e *env, port uint16, plan gateway.Transparent) string {
	t.Helper()
	// The relay's own certificate and the authority it trusts for it.
	authority := gatewaytest.NewCA(t)
	certificate, err := authority.Certificate(t.Context(), "", "relays.internal")
	if err != nil {
		t.Fatal(err)
	}
	inner := listen(t)
	listener, err := relay.NewListener(inner, &tls.Config{Certificates: []tls.Certificate{*certificate}, MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})
	running.Go(func() { _ = listener.Serve(ctx) })
	running.Go(func() {
		_ = e.gateway.ServeTransparent(ctx, listener.Service(relay.TCP), plan)
	})
	address := make(chan string, 1)
	running.Go(func() {
		err := relay.Run(ctx, relay.ClientConfig{
			Listen:  netip.MustParseAddr("127.0.0.1"),
			Ports:   []uint16{port},
			Gateway: inner.Addr().String(),
			TLS:     &tls.Config{RootCAs: authority.Pool(), ServerName: "relays.internal", MinVersion: tls.VersionTLS13},
			Token:   func(context.Context) (string, error) { return "lease-1", nil },
			// On the workload's network the relay would listen on the
			// port itself; here that is the upstream's.
			ListenStream: func(ctx context.Context, network, _ string) (net.Listener, error) {
				l, err := new(net.ListenConfig).Listen(ctx, network, "127.0.0.1:0")
				if err != nil {
					return nil, err
				}
				address <- l.Addr().String()
				return &portListener{Listener: l, port: port}, nil
			},
		})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("relay: %v", err)
		}
	})

	return <-address
}
