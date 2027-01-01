package relay_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
)

// waitingAccept accepts one stream of l in the background.
func waitingAccept(l net.Listener) <-chan net.Conn {
	got := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			got <- c
		}
	}()
	return got
}

func TestAuthorizerRefusalReachesNoAccept(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	client.ServerName = "gateway.test"
	synctest.Test(t, func(t *testing.T) {
		l, inner, stop := memoryGateway(t, server, relay.WithAuthorizer(
			func(context.Context, string, relay.Service, netip.AddrPort) error { return errors.New("expired") }))
		defer stop()
		got := waitingAccept(l.Service(relay.TCP))
		raw := connect(t, inner)
		defer func() { _ = raw.Close() }()
		c := tls.Client(raw, client)
		start := time.Now()
		write(t, c, frame)
		if b, _ := io.ReadAll(c); string(b) != "\x00" || time.Since(start) != 0 {
			t.Errorf("reply %q after %s, want a refusal at once", b, time.Since(start))
		}
		synctest.Wait()
		select {
		case <-got:
			t.Error("Accept returned the refused stream")
		default:
		}
	})
}

// An authorizer that ignores its context and says yes too late is not heard.
func TestLateAuthorizationDeliversNothing(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	client.ServerName = "gateway.test"
	synctest.Test(t, func(t *testing.T) {
		l, inner, stop := memoryGateway(t, server, relay.WithHandshakeTimeout(time.Second), relay.WithAuthorizer(
			func(context.Context, string, relay.Service, netip.AddrPort) error {
				time.Sleep(2 * time.Second)
				return nil
			}))
		defer stop()
		got := waitingAccept(l.Service(relay.TCP))
		// Without the check, delivery and timeout are both ready and one is
		// picked at random.
		for range 20 {
			raw := connect(t, inner)
			write(t, tls.Client(raw, client), frame)
			closedAfter(raw)
		}
		time.Sleep(5 * time.Second)
		select {
		case <-got:
			t.Error("a stream was delivered after its time")
		default:
		}
	})
}

func TestServeWaitsForItsGoroutines(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	client.ServerName = "gateway.test"
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		inner := newPipeListener()
		l, err := relay.NewListener(inner, server, relay.WithAuthorizer(
			func(context.Context, string, relay.Service, netip.AddrPort) error {
				<-release
				return nil
			}))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = l.Serve(ctx)
		}()
		raw := connect(t, inner)
		write(t, tls.Client(raw, client), frame)
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case <-done:
			t.Error("Serve returned while an authorizer was running")
		default:
		}
		close(release)
		<-done
		_ = raw.Close()
	})
}

func TestClosingAServiceRefusesWhatWaits(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	client.ServerName = "gateway.test"
	synctest.Test(t, func(t *testing.T) {
		l, inner, stop := memoryGateway(t, server)
		defer stop()
		raw := connect(t, inner)
		defer func() { _ = raw.Close() }()
		c := tls.Client(raw, client)
		write(t, c, frame)
		synctest.Wait()
		start := time.Now()
		_ = l.Service(relay.TCP).Close()
		if b, _ := io.ReadAll(c); string(b) != "\x00" || time.Since(start) != 0 {
			t.Errorf("reply %q after %s, want a refusal at once", b, time.Since(start))
		}
	})
}

// A relay that does not read cannot hold up Close.
func TestRefusalIsBounded(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	client.ServerName = "gateway.test"
	synctest.Test(t, func(t *testing.T) {
		l, inner, stop := memoryGateway(t, server)
		defer stop()
		raw := connect(t, inner)
		defer func() { _ = raw.Close() }()
		write(t, tls.Client(raw, client), frame)
		c := accept(t, l.Service(relay.TCP))
		start := time.Now()
		_ = c.Close()
		if d := time.Since(start); d > 6*time.Second {
			t.Errorf("Close took %s", d)
		}
	})
}

func TestListenerNeedsTLS13(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	client.ServerName = "gateway.test"
	old := client.Clone()
	old.MinVersion, old.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	oldServer := server.Clone()
	oldServer.MinVersion, oldServer.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	replaced := server.Clone()
	replaced.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { return oldServer, nil }

	t.Run("the floor", func(t *testing.T) {
		t.Parallel()
		// A configuration that leaves the floor to Go, which allows TLS 1.2.
		open := server.Clone()
		open.MinVersion = 0
		synctest.Test(t, func(t *testing.T) {
			_, inner, stop := memoryGateway(t, open)
			defer stop()
			raw := connect(t, inner)
			defer func() { _ = raw.Close() }()
			if err := tls.Client(raw, old).HandshakeContext(t.Context()); err == nil {
				t.Error("a TLS 1.2 handshake succeeded")
			}
		})
	})
	t.Run("a configuration per client", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			l, inner, stop := memoryGateway(t, replaced)
			defer stop()
			got := waitingAccept(l.Service(relay.TCP))
			raw := connect(t, inner)
			defer func() { _ = raw.Close() }()
			c := tls.Client(raw, old)
			_, _ = io.WriteString(c, frame)
			if b, _ := io.ReadAll(c); len(b) != 0 {
				t.Errorf("reply %q over TLS 1.2", b)
			}
			select {
			case <-got:
				t.Error("a TLS 1.2 stream was delivered")
			default:
			}
		})
	})
}

func TestConfigurationsAreNotChanged(t *testing.T) {
	t.Parallel()
	server, _ := pki(t)
	server.MinVersion, server.MaxVersion = 0, tls.VersionTLS12
	l := listenTCP(t, "127.0.0.1:0")
	t.Cleanup(func() { _ = l.Close() })
	if _, err := relay.NewListener(l, server); err != nil {
		t.Fatal(err)
	}
	if server.MinVersion != 0 || server.MaxVersion != tls.VersionTLS12 {
		t.Error("NewListener changed the caller's configuration")
	}
}

func TestRelayGivesUpWithoutReply(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	synctest.Test(t, func(t *testing.T) {
		gw := newPipeListener()
		go func() {
			c, err := gw.Accept()
			if err != nil {
				return
			}
			// Handshake and frame, then silence.
			_, _ = io.Copy(io.Discard, tls.Server(c, server))
		}()
		client := client.Clone()
		client.ServerName = "gateway.test"
		workload, stop := memoryRelay(t, relay.ClientConfig{
			TLS:              client,
			HandshakeTimeout: 4 * time.Second,
			Dial:             func(ctx context.Context, _, _ string) (net.Conn, error) { return gw.dial(ctx) },
		})
		defer stop()
		if d := closedAfter(connect(t, workload)); d != 4*time.Second {
			t.Errorf("closed after %s, want 4s", d)
		}
		_ = gw.Close()
	})
}

// halfCloser lets a pipe end stand for a TCP connection that can be half-closed.
type halfCloser struct{ net.Conn }

func (halfCloser) CloseWrite() error { return nil }

type halfCloseListener struct{ *pipeListener }

func (l halfCloseListener) Accept() (net.Conn, error) {
	c, err := l.pipeListener.Accept()
	if err != nil {
		return nil, err
	}
	return halfCloser{c}, nil
}

// A workload that stays silent after the gateway stopped taking its input is
// not waited for long.
func TestLingerIsBounded(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	client.ServerName = "gateway.test"
	synctest.Test(t, func(t *testing.T) {
		l, inner, stopGateway := memoryGateway(t, server)
		defer stopGateway()
		front := newPipeListener()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = relay.Run(ctx, relay.ClientConfig{
				Listen: loopback, Ports: []uint16{443}, Gateway: "127.0.0.1:1", TLS: client,
				Token:        func(context.Context) (string, error) { return testToken, nil },
				Dial:         func(ctx context.Context, _, _ string) (net.Conn, error) { return inner.dial(ctx) },
				ListenStream: func(context.Context, string, string) (net.Listener, error) { return halfCloseListener{front}, nil },
			})
		}()
		defer func() { cancel(); <-done }()
		w := connect(t, front)
		c := accept(t, l.Service(relay.TCP))
		if _, err := c.Write(nil); err != nil { // accepts
			t.Fatal(err)
		}
		_ = c.Close()
		synctest.Wait()
		write(t, w, "more input")
		if d := closedAfter(w); d != 5*time.Second {
			t.Errorf("closed after %s, want 5s", d)
		}
	})
}

func abortSetup(t *testing.T) (*relay.Conn, *net.TCPConn) {
	t.Helper()
	server, client := pki(t)
	gw := startGateway(t, "127.0.0.1:0", server)
	r := startRelay(t, relay.ClientConfig{Ports: []uint16{80}, Gateway: gw.addr, TLS: client})
	w := dial(t, r.tcp[80])
	return accept(t, gw.l.Service(relay.TCP)), w
}

func TestAbort(t *testing.T) {
	t.Parallel()
	c, w := abortSetup(t)
	write(t, c, "half an answer")
	expect(t, w, "half an answer")
	if err := c.Abort(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(w); err == nil {
		t.Error("the workload saw a clean end")
	}
	var zero relay.Conn
	if !errors.Is(zero.Abort(), net.ErrClosed) {
		t.Error("Abort of a zero Conn")
	}
}

func TestAbortBeforeAcceptance(t *testing.T) {
	t.Parallel()
	c, w := abortSetup(t)
	if err := c.Abort(); err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(w); err == nil || len(b) != 0 {
		t.Errorf("read %q, %v; want a reset", b, err)
	}
	if _, err := c.Write([]byte("x")); err == nil {
		t.Error("Write after Abort succeeded")
	}
}

func TestRelayBoundsStreamsBeingOpened(t *testing.T) {
	t.Parallel()
	_, client := pki(t)
	for name, tt := range map[string]struct{ set, want int }{"default": {0, 32}, "three": {3, 3}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var now, most, all atomic.Int64
				var mu sync.Mutex
				workload, stop := memoryRelay(t, relay.ClientConfig{
					TLS:        client,
					MaxOpening: tt.set,
					Dial: func(context.Context, string, string) (net.Conn, error) {
						all.Add(1)
						mu.Lock()
						most.Store(max(most.Load(), now.Add(1)))
						mu.Unlock()
						time.Sleep(time.Second)
						now.Add(-1)
						return nil, errors.New("no gateway")
					},
				})
				defer stop()
				var conns []net.Conn
				for range 3 * tt.want {
					conns = append(conns, connect(t, workload))
				}
				for _, c := range conns {
					closedAfter(c)
				}
				if most.Load() != int64(tt.want) || all.Load() != int64(3*tt.want) {
					t.Errorf("%d at once and %d in all, want %d and %d", most.Load(), all.Load(), tt.want, 3*tt.want)
				}
			})
		})
	}
}

// Waiting for a turn takes half of the handshake timeout at most, and no stream
// is started after that.
func TestWaitingToOpenTimesOut(t *testing.T) {
	t.Parallel()
	_, client := pki(t)
	synctest.Test(t, func(t *testing.T) {
		var dials atomic.Int64
		workload, stop := memoryRelay(t, relay.ClientConfig{
			TLS: client, MaxOpening: 1,
			Dial: func(context.Context, string, string) (net.Conn, error) {
				dials.Add(1)
				time.Sleep(time.Hour) // ignores ctx: the turn is not given back
				return nil, errors.New("no gateway")
			},
		})
		defer stop()
		first := connect(t, workload)
		synctest.Wait()
		if d := closedAfter(connect(t, workload)); d != 5*time.Second {
			t.Errorf("closed after %s, want 5s", d)
		}
		closedAfter(first)
		if n := dials.Load(); n != 1 {
			t.Errorf("%d streams started, want 1", n)
		}
	})
}

func TestConnectionFromOutsideIsReset(t *testing.T) {
	t.Parallel()
	_, client := pki(t)
	synctest.Test(t, func(t *testing.T) {
		var dials atomic.Int64
		var logs logBuffer
		workload, stop := memoryRelay(t, relay.ClientConfig{
			TLS:     client,
			Logger:  logs.logger(),
			Sources: []netip.Prefix{netip.MustParsePrefix("10.5.1.1/16")},
			Dial: func(context.Context, string, string) (net.Conn, error) {
				dials.Add(1)
				return nil, errors.New("no gateway")
			},
		})
		defer stop()
		from := func(ip net.IP) {
			workload.remote = &net.TCPAddr{IP: ip, Port: 5555}
			closedAfter(connect(t, workload))
		}
		from(net.IPv4(10, 99, 0, 9))
		if n := dials.Load(); n != 0 {
			t.Errorf("dialed %d times for a connection from outside", n)
		}
		from(net.IPv4(10, 5, 200, 1))
		if n := dials.Load(); n != 1 {
			t.Errorf("dialed %d times for a listed source", n)
		}
		if !strings.Contains(logs.String(), "outside the listen network") {
			t.Error("not logged")
		}
	})
}

func TestRunRefusesWhatItCannotConfine(t *testing.T) {
	t.Parallel()
	_, client := pki(t)
	c := relay.ClientConfig{
		Listen: netip.MustParseAddr("192.0.2.1"), Ports: []uint16{80}, Gateway: "gateway.test:443", TLS: client,
		Token: func(context.Context) (string, error) { return testToken, nil },
		ListenStream: func(context.Context, string, string) (net.Listener, error) {
			t.Error("listened")
			return nil, errors.New("no")
		},
	}
	err := relay.Run(t.Context(), c)
	if !errors.Is(err, relay.ErrInvalidConfig) || !strings.Contains(err.Error(), "no interface holds") {
		t.Errorf("Run = %v", err)
	}
}
