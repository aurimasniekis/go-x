package relay_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/network/relay"
)

func TestStreamKeepsTheDialledAddress(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	gw := startGateway(t, "127.0.0.1:0", server)
	r := startRelay(t, relay.ClientConfig{Ports: []uint16{80, 443}, Gateway: gw.addr, TLS: client})

	for _, port := range []uint16{80, 443} {
		w := dial(t, r.tcp[port])
		c := accept(t, gw.l.Service(relay.TCP))
		if got, want := c.LocalAddr().String(), w.RemoteAddr().String(); got != want {
			t.Errorf("LocalAddr = %s, the workload dialed %s", got, want)
		}
		if c.Token() != testToken || c.Service() != relay.TCP {
			t.Errorf("Token, Service = %q, %v", c.Token(), c.Service())
		}
		write(t, w, "ping")
		expect(t, c, "ping")
		write(t, c, "pong")
		expect(t, w, "pong")
	}
}

func TestServerSpeaksFirst(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	gw := startGateway(t, "127.0.0.1:0", server)
	r := startRelay(t, relay.ClientConfig{Ports: []uint16{22}, Gateway: gw.addr, TLS: client})

	w := dial(t, r.tcp[22])
	c := accept(t, gw.l.Service(relay.TCP))
	write(t, c, "banner")
	expect(t, w, "banner")
}

func TestHalfClose(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	gw := startGateway(t, "127.0.0.1:0", server)
	r := startRelay(t, relay.ClientConfig{Ports: []uint16{80}, Gateway: gw.addr, TLS: client})

	t.Run("workload ends first", func(t *testing.T) {
		t.Parallel()
		w := dial(t, r.tcp[80])
		write(t, w, "request")
		if err := w.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		c := accept(t, gw.l.Service(relay.TCP))
		expect(t, c, "request")
		expectEOF(t, c)
		write(t, c, "answer after the end of the request")
		if err := c.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		expect(t, w, "answer after the end of the request")
		expectEOF(t, w)
	})
}

func TestHalfCloseByGateway(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	gw := startGateway(t, "127.0.0.1:0", server)
	r := startRelay(t, relay.ClientConfig{Ports: []uint16{80}, Gateway: gw.addr, TLS: client})

	w := dial(t, r.tcp[80])
	c := accept(t, gw.l.Service(relay.TCP))
	write(t, c, "done")
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	expect(t, w, "done")
	expectEOF(t, w)
	write(t, w, "still sending")
	if err := w.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	expect(t, c, "still sending")
	expectEOF(t, c)
}

func TestBrokenConnectionIsNotACleanEnd(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	gw := startGateway(t, "127.0.0.1:0", server)
	r := startRelay(t, relay.ClientConfig{Ports: []uint16{80}, Gateway: gw.addr, TLS: client})

	w := dial(t, r.tcp[80])
	c := accept(t, gw.l.Service(relay.TCP))
	write(t, w, "half a request")
	expect(t, c, "half a request")
	if err := w.SetLinger(0); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil { // sends a reset
		t.Fatal(err)
	}
	if _, err := io.ReadAll(c); err == nil {
		t.Error("the gateway saw a clean end of a reset connection")
	}
}

// A gateway that goes away in the middle of an answer closes its connection
// without close_notify. The workload must not take the answer for complete.
func TestTruncatedAnswerIsAReset(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	l := listenTCP(t, "127.0.0.1:0")
	t.Cleanup(func() { _ = l.Close() })
	cut := make(chan struct{})
	go func() {
		raw, err := l.Accept()
		if err != nil {
			return
		}
		tc := tls.Server(raw, server)
		if _, err := io.ReadFull(tc, make([]byte, 2+5+4+len(testToken))); err == nil {
			_, _ = tc.Write([]byte("\x01half an answer"))
		}
		<-cut
		_ = raw.Close()
	}()
	r := startRelay(t, relay.ClientConfig{Ports: []uint16{80}, Gateway: l.Addr().String(), TLS: client})

	w := dial(t, r.tcp[80])
	expect(t, w, "half an answer")
	close(cut)
	if _, err := io.ReadAll(w); err == nil {
		t.Error("the workload saw a clean end of a cut answer")
	}
}

func TestConcurrentStreams(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	gw := startGateway(t, "127.0.0.1:0", server)
	r := startRelay(t, relay.ClientConfig{Ports: []uint16{80}, Gateway: gw.addr, TLS: client})
	const streams = 20
	go func() {
		for {
			c, err := gw.l.Service(relay.TCP).Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	var wg sync.WaitGroup
	for i := range streams {
		w := dial(t, r.tcp[80])
		wg.Go(func() {
			want := fmt.Sprint("stream ", i)
			if _, err := io.WriteString(w, want); err != nil {
				t.Error(err)
			}
			if err := w.CloseWrite(); err != nil {
				t.Error(err)
			}
			if got, err := io.ReadAll(w); err != nil || string(got) != want {
				t.Errorf("read %q, %v; want %q", got, err, want)
			}
		})
	}
	wg.Wait()
}

// recorder is a gateway that completes the handshake, reads the frame, sends
// reply and keeps whatever else arrives.
type recorder struct {
	addr     string
	received chan []byte
}

func startRecorder(t *testing.T, c *tls.Config, reply []byte) recorder {
	t.Helper()
	l := listenTCP(t, "127.0.0.1:0")
	t.Cleanup(func() { _ = l.Close() })
	rec := recorder{addr: l.Addr().String(), received: make(chan []byte, 1)}
	go func() {
		raw, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = raw.Close() }()
		tc := tls.Server(raw, c)
		var size [2]byte
		if _, err := io.ReadFull(tc, size[:]); err != nil {
			rec.received <- nil
			return
		}
		frame := make([]byte, int(size[0])<<8|int(size[1]))
		if _, err := io.ReadFull(tc, frame); err != nil {
			rec.received <- nil
			return
		}
		if _, err := tc.Write(reply); err != nil {
			rec.received <- nil
			return
		}
		if len(reply) == 0 {
			_ = tc.CloseWrite()
		}
		rest, _ := io.ReadAll(tc)
		rec.received <- append([]byte{}, rest...)
	}()
	return rec
}

func TestNoWorkloadByteBeforeAcceptance(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	otherServer, _ := pki(t)
	old := server.Clone()
	old.MinVersion, old.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	otherName := client.Clone()
	otherName.ServerName = "someone.else.test"

	tests := []struct {
		name      string
		server    *tls.Config
		client    *tls.Config
		reply     []byte
		handshake bool // the frame arrives
	}{
		{name: "certificate of another authority", server: otherServer, client: client, reply: []byte{1}},
		{name: "certificate for another name", server: server, client: otherName, reply: []byte{1}},
		{name: "TLS 1.2", server: old, client: client, reply: []byte{1}},
		{name: "refusal", server: server, client: client, reply: []byte{0}, handshake: true},
		{name: "unknown reply", server: server, client: client, reply: []byte{7}, handshake: true},
		{name: "no reply", server: server, client: client, handshake: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := startRecorder(t, tt.server, tt.reply)
			r := startRelay(t, relay.ClientConfig{Ports: []uint16{80}, Gateway: rec.addr, TLS: tt.client})
			// Sent before the gateway has answered.
			refused(t, r.tcp[80], "secret request")
			got := <-rec.received
			if tt.handshake != (got != nil) {
				t.Errorf("frame arrived: %t, want %t", got != nil, tt.handshake)
			}
			if len(got) != 0 {
				t.Errorf("the gateway received %q of the workload", got)
			}
		})
	}
}

func TestListenerRefuses(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	var expired atomic.Bool
	expired.Store(true)
	gw := startGateway(t, "127.0.0.1:0", server, relay.WithAuthorizer(
		func(_ context.Context, token string, s relay.Service, local netip.AddrPort) error {
			if token != testToken || s != relay.TCP || local.Addr() != loopback {
				return errors.New("unexpected request")
			}
			if expired.Load() {
				return errors.New("expired")
			}
			return nil
		}))
	r := startRelay(t, relay.ClientConfig{Ports: []uint16{80}, Gateway: gw.addr, TLS: client})

	// The authorizer refuses: nothing reaches Accept.
	refused(t, r.tcp[80], "refused request")

	// The next accepted stream is the one made after the token became valid.
	expired.Store(false)
	w := dial(t, r.tcp[80])
	write(t, w, "allowed request")
	expect(t, accept(t, gw.l.Service(relay.TCP)), "allowed request")
}

func TestCloseBeforeUseRefuses(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	gw := startGateway(t, "127.0.0.1:0", server)
	var logs logBuffer
	r := startRelay(t, relay.ClientConfig{Ports: []uint16{80}, Gateway: gw.addr, TLS: client, Logger: logs.logger()})

	w := dial(t, r.tcp[80])
	write(t, w, "request")
	c := accept(t, gw.l.Service(relay.TCP))
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	expectCut(t, w)
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Error("Read after Close succeeded")
	}
	r.stop()
	if !strings.Contains(logs.String(), "the gateway refused the stream") {
		t.Errorf("the relay was not told of the refusal:\n%s", logs.String())
	}
}

func TestUnreachableGatewayAndRestart(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	gw := startGateway(t, "127.0.0.1:0", server)
	address := gw.addr
	r := startRelay(t, relay.ClientConfig{Ports: []uint16{80}, DNS: true, Gateway: address, TLS: client})

	use := func(gw gateway, id uint16) {
		t.Helper()
		w := dial(t, r.tcp[80])
		write(t, w, "ping")
		expect(t, accept(t, gw.l.Service(relay.TCP)), "ping")

		u := dialUDP(t, r.udp)
		send(t, u, dnsQuery(id, 0))
		c := accept(t, gw.l.Service(relay.DNS))
		go answerDNS(c, 0)
		if got := receive(t, u); got[3]&0x0f != 0 {
			t.Fatalf("DNS answer %x", got)
		}
		t.Cleanup(func() { _ = c.Close() })
		_ = c.Close()
	}
	use(gw, 1)

	gw.stop()
	refused(t, r.tcp[80], "ping")
	u := dialUDP(t, r.udp)
	// The old stream may not be known to be gone yet; ask until the answer.
	var got []byte
	for got == nil {
		got = tryExchange(u, dnsQuery(2, 0))
	}
	if got[3]&0x0f != 2 {
		t.Errorf("answer without a gateway: %x, want SERVFAIL", got)
	}

	use(startGateway(t, address, server), 3)
}

func TestOnlyTheGatewayIsDialled(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	gw := startGateway(t, "127.0.0.1:0", server)
	r := startRelay(t, relay.ClientConfig{Ports: []uint16{80}, DNS: true, Gateway: gw.addr, TLS: client})

	w := dial(t, r.tcp[80])
	write(t, w, "CONNECT elsewhere.test:443 HTTP/1.1\r\nHost: elsewhere.test\r\n\r\n")
	c := accept(t, gw.l.Service(relay.TCP))
	expect(t, c, "CONNECT elsewhere.test:443 ")

	u := dialUDP(t, r.udp)
	send(t, u, dnsQuery(1, 0))
	d := accept(t, gw.l.Service(relay.DNS))
	go answerDNS(d, 0)
	receive(t, u)
	dial(t, r.tcp[53])
	accept(t, gw.l.Service(relay.DNS))

	dials := r.dials()
	if len(dials) != 3 || slices.ContainsFunc(dials, func(a string) bool { return a != gw.addr }) {
		t.Errorf("dialed %v, want 3 times %s", dials, gw.addr)
	}
}

func TestTokenIsNowhere(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	var logs logBuffer
	var refuse, fail atomic.Bool
	gw := startGateway(t, "127.0.0.1:0", server, relay.WithLogger(logs.logger()), relay.WithAuthorizer(
		func(_ context.Context, token string, _ relay.Service, _ netip.AddrPort) error {
			if refuse.Load() {
				return fmt.Errorf("token %s is revoked", token)
			}
			return nil
		}))
	config := relay.ClientConfig{
		Ports: []uint16{80}, Gateway: gw.addr, TLS: client, Logger: logs.logger(),
		Token: func(context.Context) (string, error) {
			if fail.Load() {
				return "", errors.New("cannot renew " + testToken)
			}
			return testToken, nil
		},
	}
	r := startRelay(t, config)

	w := dial(t, r.tcp[80])
	write(t, w, "x")
	c := accept(t, gw.l.Service(relay.TCP))
	expect(t, c, "x")
	printed := fmt.Sprintf("%v %+v %#v %s", c, *c, c, c.Conn)

	refuse.Store(true)
	refused(t, r.tcp[80], "")
	fail.Store(true)
	refused(t, r.tcp[80], "")

	r.stop()
	gw.stop()
	printed += fmt.Sprintf("%v %+v %#v", config, gw.l, config)
	all := logs.String() + printed + r.err().Error()
	if !strings.Contains(all, "connection refused") || !strings.Contains(all, "the source failed") {
		t.Fatalf("the failures were not logged:\n%s", logs.String())
	}
	if strings.Contains(all, testToken) || strings.Contains(all, fmt.Sprintf("%x", testToken)) {
		t.Errorf("the token leaked:\n%s", all)
	}
}

func TestPanickingCallbacksRefuse(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	var panics atomic.Bool
	panics.Store(true)
	gw := startGateway(t, "127.0.0.1:0", server, relay.WithAuthorizer(
		func(context.Context, string, relay.Service, netip.AddrPort) error {
			if panics.Load() {
				panic("authorizer")
			}
			return nil
		}))
	var tokenPanics atomic.Bool
	tokenPanics.Store(true)
	r := startRelay(t, relay.ClientConfig{
		Ports: []uint16{80}, Gateway: gw.addr, TLS: client,
		Token: func(context.Context) (string, error) {
			if tokenPanics.Load() {
				panic("token")
			}
			return testToken, nil
		},
	})
	refused(t, r.tcp[80], "")
	tokenPanics.Store(false)
	refused(t, r.tcp[80], "")
	panics.Store(false)
	w := dial(t, r.tcp[80])
	write(t, w, "ok")
	expect(t, accept(t, gw.l.Service(relay.TCP)), "ok")
}

func TestRunRefusesConfiguration(t *testing.T) {
	t.Parallel()
	_, client := pki(t)
	insecure := client.Clone()
	insecure.InsecureSkipVerify = true //nolint:gosec // G402: Run has to refuse it
	token := func(context.Context) (string, error) { return testToken, nil }

	tests := []struct {
		name   string
		change func(*relay.ClientConfig)
	}{
		{"no listen address", func(c *relay.ClientConfig) { c.Listen = netip.Addr{} }},
		{"unspecified IPv4", func(c *relay.ClientConfig) { c.Listen = netip.IPv4Unspecified() }},
		{"unspecified IPv6", func(c *relay.ClientConfig) { c.Listen = netip.IPv6Unspecified() }},
		{"unspecified mapped", func(c *relay.ClientConfig) { c.Listen = netip.MustParseAddr("::ffff:0.0.0.0") }},
		{"multicast", func(c *relay.ClientConfig) { c.Listen = netip.MustParseAddr("224.0.0.1") }},
		{"nothing to accept", func(c *relay.ClientConfig) { c.Ports = nil }},
		{"port 0", func(c *relay.ClientConfig) { c.Ports = []uint16{0} }},
		{"port twice", func(c *relay.ClientConfig) { c.Ports = []uint16{80, 443, 80} }},
		{"port 53 and DNS", func(c *relay.ClientConfig) { c.Ports = []uint16{53}; c.DNS = true }},
		{"no gateway", func(c *relay.ClientConfig) { c.Gateway = "" }},
		{"gateway without host", func(c *relay.ClientConfig) { c.Gateway = ":443" }},
		{"gateway without port", func(c *relay.ClientConfig) { c.Gateway = "gateway.test:0" }},
		{"gateway with a service name", func(c *relay.ClientConfig) { c.Gateway = "gateway.test:https" }},
		{"unspecified gateway", func(c *relay.ClientConfig) { c.Gateway = "0.0.0.0:443" }},
		{"no TLS", func(c *relay.ClientConfig) { c.TLS = nil }},
		{"no verification", func(c *relay.ClientConfig) { c.TLS = insecure }},
		{"no token", func(c *relay.ClientConfig) { c.Token = nil }},
		{"negative timeout", func(c *relay.ClientConfig) { c.HandshakeTimeout = -1 }},
		{"negative streams", func(c *relay.ClientConfig) { c.MaxStreams = -1 }},
		{"negative opening", func(c *relay.ClientConfig) { c.MaxOpening = -1 }},
		{"negative DNS stream age", func(c *relay.ClientConfig) { c.DNSStreamAge = -1 }},
		{"every source", func(c *relay.ClientConfig) { c.Sources = []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")} }},
		{"no source prefix", func(c *relay.ClientConfig) { c.Sources = []netip.Prefix{{}} }},
		{"gateway is the relay", func(c *relay.ClientConfig) { c.Gateway = "127.0.0.1:80" }},
		{"gateway is the relay's DNS", func(c *relay.ClientConfig) { c.Gateway, c.DNS = "127.0.0.1:53", true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := relay.ClientConfig{
				Listen: loopback, Ports: []uint16{80}, Gateway: "gateway.test:443", TLS: client, Token: token,
				ListenStream: func(context.Context, string, string) (net.Listener, error) {
					t.Error("listened")
					return nil, errors.New("no")
				},
			}
			tt.change(&c)
			if err := relay.Run(t.Context(), c); !errors.Is(err, relay.ErrInvalidConfig) {
				t.Errorf("Run = %v, want ErrInvalidConfig", err)
			}
		})
	}
}

func TestRunErrors(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	gw := startGateway(t, "127.0.0.1:0", server)
	boom := errors.New("boom")
	base := relay.ClientConfig{
		Listen: loopback, Gateway: gw.addr, TLS: client,
		Token: func(context.Context) (string, error) { return testToken, nil },
	}
	anywhere := func(ctx context.Context, network, _ string) (net.Listener, error) {
		return (&net.ListenConfig{}).Listen(ctx, network, "127.0.0.1:0")
	}

	t.Run("TCP listen", func(t *testing.T) {
		t.Parallel()
		c := base
		c.Ports = []uint16{80}
		c.ListenStream = func(context.Context, string, string) (net.Listener, error) { return nil, boom }
		if err := relay.Run(t.Context(), c); !errors.Is(err, boom) {
			t.Errorf("Run = %v", err)
		}
	})
	t.Run("TCP 53 listen", func(t *testing.T) {
		t.Parallel()
		c := base
		c.DNS = true
		c.ListenStream = func(context.Context, string, string) (net.Listener, error) { return nil, boom }
		if err := relay.Run(t.Context(), c); !errors.Is(err, boom) {
			t.Errorf("Run = %v", err)
		}
	})
	t.Run("UDP listen", func(t *testing.T) {
		t.Parallel()
		c := base
		c.DNS = true
		c.ListenStream = anywhere
		c.ListenPacket = func(context.Context, string, string) (net.PacketConn, error) { return nil, boom }
		if err := relay.Run(t.Context(), c); !errors.Is(err, boom) {
			t.Errorf("Run = %v", err)
		}
	})
	t.Run("a listener closes", func(t *testing.T) {
		t.Parallel()
		c := base
		c.Ports = []uint16{80}
		c.ListenStream = func(ctx context.Context, network, address string) (net.Listener, error) {
			l, err := anywhere(ctx, network, address)
			if err == nil {
				err = l.Close()
			}
			return l, err
		}
		if err := relay.Run(t.Context(), c); !errors.Is(err, net.ErrClosed) {
			t.Errorf("Run = %v", err)
		}
	})
	t.Run("context", func(t *testing.T) {
		t.Parallel()
		c := base
		c.Ports = []uint16{80}
		r := startRelay(t, c)
		w := dial(t, r.tcp[80])
		write(t, w, "x")
		conn := accept(t, gw.l.Service(relay.TCP))
		expect(t, conn, "x")
		r.stop()
		if err := r.err(); !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
		expectCut(t, w)
		if _, err := io.ReadAll(conn); err == nil {
			t.Error("a cut stream ended cleanly")
		}
	})
}

func TestNewListenerAndService(t *testing.T) {
	t.Parallel()
	server, _ := pki(t)
	l := listenTCP(t, "127.0.0.1:0")
	t.Cleanup(func() { _ = l.Close() })

	bad := []struct {
		name   string
		l      net.Listener
		config *tls.Config
		opt    relay.ListenerOption
	}{
		{"no listener", nil, server, nil},
		{"no TLS", l, nil, nil},
		{"no certificate", l, &tls.Config{MinVersion: tls.VersionTLS13}, nil},
		{"nil authorizer", l, server, relay.WithAuthorizer(nil)},
		{"no pending", l, server, relay.WithMaxPending(0)},
		{"no timeout", l, server, relay.WithHandshakeTimeout(0)},
		{"no authorize timeout", l, server, relay.WithAuthorizeTimeout(0)},
	}
	for _, tt := range bad {
		var opts []relay.ListenerOption
		if tt.opt != nil {
			opts = append(opts, tt.opt)
		}
		if _, err := relay.NewListener(tt.l, tt.config, opts...); !errors.Is(err, relay.ErrInvalidOption) {
			t.Errorf("%s: %v, want ErrInvalidOption", tt.name, err)
		}
	}

	gw := startGateway(t, "127.0.0.1:0", server)
	if a := gw.l.Service(relay.TCP).Addr().String(); a != gw.addr {
		t.Errorf("Addr = %s", a)
	}
	if gw.l.Service(relay.DNS) != gw.l.Service(relay.DNS) {
		t.Error("two listeners for one service")
	}
	if _, err := gw.l.Service(9).Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Accept of an unknown service = %v", err)
	}
	gw.stop()
	if _, err := gw.l.Service(relay.TCP).Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Accept after Serve = %v", err)
	}
	if err := gw.l.Serve(t.Context()); !errors.Is(err, relay.ErrAlreadyServing) {
		t.Errorf("second Serve = %v", err)
	}

	closed, err := relay.NewListener(l, server)
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	if err := closed.Serve(t.Context()); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Serve on a closed listener = %v", err)
	}
}

func TestZeroConnAndService(t *testing.T) {
	t.Parallel()
	var c relay.Conn
	if c.Token() != "" || c.Service() != 0 || !errors.Is(c.CloseWrite(), net.ErrClosed) {
		t.Error("a zero Conn is not empty")
	}
	for s, want := range map[relay.Service]string{relay.TCP: "tcp", relay.DNS: "dns", 0: "unknown"} {
		if s.String() != want {
			t.Errorf("String() = %q, want %q", s.String(), want)
		}
	}
}
