package gateway_test

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// portListener accepts on loopback and reports, as a relay does, that each
// connection was opened to the port of the test's choice.
type portListener struct {
	net.Listener
	port     uint16
	accepted atomic.Int32
}

type portConn struct {
	net.Conn
	port    uint16
	aborted *atomic.Bool
}

func (c *portConn) LocalAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 9, 9, 9}), c.port))
}

func (c *portConn) CloseWrite() error { return c.Conn.(*net.TCPConn).CloseWrite() }

func (l *portListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.accepted.Add(1)
	return &portConn{Conn: c, port: l.port}, nil
}

// SetLinger lets a relay reset the connection, as it does a *net.TCPConn.
func (c *portConn) SetLinger(seconds int) error { return c.Conn.(*net.TCPConn).SetLinger(seconds) }

func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func portOf(t *testing.T, address string) uint16 {
	t.Helper()
	_, p, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.ParseUint(p, 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	return uint16(n)
}

// byAddress identifies every connection as the user.
func byAddress(user string) gateway.ConnAuthenticator {
	return gateway.ConnAuthenticatorFunc(func(context.Context, net.Conn) (gateway.Identity, error) {
		return gateway.Identity{ID: user, Tenant: "blue"}, nil
	})
}

// transparent is one served transparent listener.
type transparent struct {
	l      *portListener
	addr   string
	cancel context.CancelFunc
	served chan error
}

// next waits for the next summary.
func (e *env) next() gateway.Summary {
	e.t.Helper()
	select {
	case s := <-e.summary:
		return s
	case <-time.After(10 * time.Second):
		e.t.Fatal("no flow ended")
		return gateway.Summary{}
	}
}

func portText(p uint16) string { return strconv.Itoa(int(p)) }

// serve runs ServeTransparent on a loopback listener whose connections say
// they were opened to port.
func serve(t *testing.T, g *gateway.Gateway, port uint16, plan gateway.Transparent) *transparent {
	t.Helper()
	l := &portListener{Listener: listen(t), port: port}
	ctx, cancel := context.WithCancel(context.Background())
	s := &transparent{l: l, addr: l.Addr().String(), cancel: cancel, served: make(chan error, 1)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.served <- g.ServeTransparent(ctx, l, plan)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return s
}

// on serves what the port is for.
func on(port uint16, s gateway.Service) gateway.Transparent {
	return gateway.Transparent{Services: map[uint16]gateway.Service{port: s}}
}

// client believes it talks to the host: it uses no proxy, and what it dials
// arrives at the transparent listener.
func (s *transparent) client(t *testing.T, tlsConfig *tls.Config) *http.Client {
	t.Helper()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, s.addr)
		},
		TLSClientConfig:   tlsConfig,
		ForceAttemptHTTP2: true,
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{
		Transport:     transport,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (s *transparent) dial(t *testing.T) net.Conn {
	t.Helper()
	c, err := new(net.Dialer).DialContext(t.Context(), "tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	return c
}

// tlsTo opens a TLS connection that names the server.
func (s *transparent) tlsTo(t *testing.T, config *tls.Config) (*tls.Conn, error) {
	t.Helper()
	c := tls.Client(s.dial(t), config)
	return c, c.HandshakeContext(t.Context())
}

// transparentEnv is a gateway that identifies connections as alice.
func transparentEnv(t *testing.T, opts ...gateway.Option) *env {
	t.Helper()
	return newEnv(t, append([]gateway.Option{gateway.WithConnAuthenticator(byAddress("alice"))}, opts...)...)
}

// caConfig trusts the gateway's authority for the name.
func (e *env) caConfig(name string) *tls.Config {
	return &tls.Config{RootCAs: e.ca.Pool(), ServerName: name, MinVersion: tls.VersionTLS12}
}

// counter is an upstream that counts connections and keeps what they sent.
type counter struct {
	l        net.Listener
	accepted atomic.Int32
	probes   int32
	seen     chan struct{}

	mu    sync.Mutex
	conns []net.Conn
	bytes []byte
	done  sync.WaitGroup
}

func newCounter(t *testing.T) *counter {
	t.Helper()
	c := &counter{l: listen(t), seen: make(chan struct{}, 10000)}
	c.done.Go(func() {
		for {
			conn, err := c.l.Accept()
			if err != nil {
				return
			}
			c.mu.Lock()
			c.conns = append(c.conns, conn)
			c.mu.Unlock()
			c.accepted.Add(1)
			c.seen <- struct{}{}
			c.done.Go(func() {
				buf := make([]byte, 4<<10)
				for {
					n, err := conn.Read(buf)
					c.mu.Lock()
					c.bytes = append(c.bytes, buf[:n]...)
					c.mu.Unlock()
					if err != nil {
						_ = conn.Close()
						return
					}
					_, _ = conn.Write(buf[:n])
				}
			})
		}
	})
	t.Cleanup(func() {
		_ = c.l.Close()
		c.mu.Lock()
		for _, conn := range c.conns {
			_ = conn.Close()
		}
		c.mu.Unlock()
		c.done.Wait()
	})
	return c
}

func (c *counter) port(t *testing.T) uint16 { return portOf(t, c.l.Addr().String()) }

// connections returns how many connections others have opened. Connections are
// accepted in the order they were made, so once a probe of its own is in, all
// earlier ones are counted.
func (c *counter) connections(t *testing.T) int {
	t.Helper()
	probe, err := new(net.Dialer).DialContext(t.Context(), "tcp", c.l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Close() }()
	c.probes++
	local := probe.LocalAddr().String()
	timeout := time.After(10 * time.Second)
	for {
		c.mu.Lock()
		found := false
		for _, conn := range c.conns {
			found = found || conn.RemoteAddr().String() == local
		}
		total := len(c.conns)
		c.mu.Unlock()
		if found {
			return total - int(c.probes)
		}
		select {
		case <-c.seen:
		case <-timeout:
			t.Fatal(errors.New("the probe was not accepted"))
		}
	}
}
