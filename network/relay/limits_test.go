package relay_test

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
)

// memoryGateway serves a listener over pipes. It must be called in a synctest
// bubble; stop ends it.
func memoryGateway(t *testing.T, server *tls.Config, opts ...relay.ListenerOption) (*relay.Listener, *pipeListener, func()) {
	t.Helper()
	inner := newPipeListener()
	l, err := relay.NewListener(inner, server, opts...)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = l.Serve(ctx)
	}()
	return l, inner, func() { cancel(); <-done }
}

// memoryRelay runs a relay with one TCP listener over pipes.
func memoryRelay(t *testing.T, c relay.ClientConfig) (*pipeListener, func()) {
	t.Helper()
	workload := newPipeListener()
	c.Listen = loopback
	c.Ports = []uint16{443}
	c.Gateway = "127.0.0.1:1"
	c.Token = func(context.Context) (string, error) { return testToken, nil }
	c.ListenStream = func(context.Context, string, string) (net.Listener, error) { return workload, nil }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = relay.Run(ctx, c)
	}()
	return workload, func() { cancel(); <-done }
}

func connect(t *testing.T, l *pipeListener) net.Conn {
	t.Helper()
	c, err := l.dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// closedAfter reads until the peer closes and returns how long that took.
func closedAfter(c net.Conn) time.Duration {
	start := time.Now()
	_, _ = io.Copy(io.Discard, c)
	return time.Since(start)
}

const frame = "\x00\x0a\x01\x01\x04\x7f\x00\x00\x01\x00\x50t" // TCP, 127.0.0.1:80, token "t"

func TestListenerClosesSlowPeers(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	client.ServerName = "gateway.test"
	tests := []struct {
		name string
		send func(t *testing.T, raw net.Conn)
	}{
		{"silent", func(*testing.T, net.Conn) {}},
		{"half a hello", func(_ *testing.T, raw net.Conn) { _, _ = raw.Write([]byte{22, 3, 1}) }},
		{"no frame", func(t *testing.T, raw net.Conn) {
			t.Helper()
			if err := tls.Client(raw, client).HandshakeContext(t.Context()); err != nil {
				t.Error(err)
			}
		}},
		{"half a frame", func(t *testing.T, raw net.Conn) {
			t.Helper()
			if _, err := tls.Client(raw, client).Write([]byte(frame[:5])); err != nil {
				t.Error(err)
			}
		}},
		{"nobody accepts", func(t *testing.T, raw net.Conn) {
			t.Helper()
			if _, err := tls.Client(raw, client).Write([]byte(frame)); err != nil {
				t.Error(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				_, inner, stop := memoryGateway(t, server, relay.WithHandshakeTimeout(3*time.Second))
				defer stop()
				raw := connect(t, inner)
				defer func() { _ = raw.Close() }()
				start := time.Now()
				tt.send(t, raw)
				closedAfter(raw)
				if got := time.Since(start); got != 3*time.Second {
					t.Errorf("closed after %s, want 3s", got)
				}
			})
		})
	}
}

// A frame for a service that does not exist, and one the listener cannot read,
// are answered with a refusal at once.
func TestListenerRefusesFrames(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	client.ServerName = "gateway.test"
	tests := []struct {
		name  string
		frame string
		reply string
	}{
		{"unknown service", "\x00\x0a\x01\x09\x04\x7f\x00\x00\x01\x00\x50t", "\x00"},
		{"unknown version", "\x00\x0a\x02\x01\x04\x7f\x00\x00\x01\x00\x50t", ""},
		{"too long", "\x0f\xff", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				_, inner, stop := memoryGateway(t, server)
				defer stop()
				raw := connect(t, inner)
				defer func() { _ = raw.Close() }()
				c := tls.Client(raw, client)
				start := time.Now()
				write(t, c, tt.frame)
				got, _ := io.ReadAll(c)
				if string(got) != tt.reply {
					t.Errorf("reply %q, want %q", got, tt.reply)
				}
				if d := time.Since(start); d != 0 {
					t.Errorf("refused after %s", d)
				}
			})
		})
	}
}

func TestListenerClosedService(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	client.ServerName = "gateway.test"
	synctest.Test(t, func(t *testing.T) {
		l, inner, stop := memoryGateway(t, server)
		defer stop()
		_ = l.Service(relay.TCP).Close()
		raw := connect(t, inner)
		defer func() { _ = raw.Close() }()
		c := tls.Client(raw, client)
		write(t, c, frame)
		if got, _ := io.ReadAll(c); string(got) != "\x00" {
			t.Errorf("reply %q, want a refusal", got)
		}
		if d := closedAfter(raw); d != 0 {
			t.Errorf("closed after %s", d)
		}
	})
}

func TestListenerBoundsPending(t *testing.T) {
	t.Parallel()
	server, _ := pki(t)
	synctest.Test(t, func(t *testing.T) {
		_, inner, stop := memoryGateway(t, server, relay.WithMaxPending(2), relay.WithHandshakeTimeout(time.Minute))
		defer stop()
		var held []net.Conn
		for range 2 {
			held = append(held, connect(t, inner))
		}
		extra := connect(t, inner)
		if d := closedAfter(extra); d != 0 {
			t.Errorf("the third connection was held for %s", d)
		}
		for _, c := range held {
			if d := closedAfter(c); d > time.Minute {
				t.Errorf("held for %s", d)
			}
		}
		// The places are free again, once the listener is done with them.
		synctest.Wait()
		again := connect(t, inner)
		if d := closedAfter(again); d != time.Minute {
			t.Errorf("closed after %s, want a minute", d)
		}
	})
}

func TestServeEndCutsPending(t *testing.T) {
	t.Parallel()
	server, _ := pki(t)
	synctest.Test(t, func(t *testing.T) {
		_, inner, stop := memoryGateway(t, server)
		raw := connect(t, inner)
		synctest.Wait()
		start := time.Now()
		stop()
		closedAfter(raw)
		if d := time.Since(start); d != 0 {
			t.Errorf("closed after %s", d)
		}
	})
}

func TestRelayGivesUpOnSilentGateway(t *testing.T) {
	t.Parallel()
	_, client := pki(t)
	synctest.Test(t, func(t *testing.T) {
		silent := newPipeListener()
		go func() {
			c, err := silent.Accept()
			if err == nil {
				_, _ = io.Copy(io.Discard, c)
			}
		}()
		workload, stop := memoryRelay(t, relay.ClientConfig{
			TLS:              client,
			HandshakeTimeout: 4 * time.Second,
			Dial:             func(ctx context.Context, _, _ string) (net.Conn, error) { return silent.dial(ctx) },
		})
		defer stop()
		w := connect(t, workload)
		if d := closedAfter(w); d != 4*time.Second {
			t.Errorf("closed after %s, want 4s", d)
		}
		_ = silent.Close()
	})
}

// memoryPair connects a relay to a gateway over pipes and returns one stream.
func memoryPair(t *testing.T, c relay.ClientConfig) (workload, gw net.Conn, stop func()) {
	t.Helper()
	server, client := pki(t)
	l, inner, stopGateway := memoryGateway(t, server)
	c.TLS = client
	c.TLS.ServerName = "gateway.test"
	c.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) { return inner.dial(ctx) }
	front, stopRelay := memoryRelay(t, c)
	workload = connect(t, front)
	gw, err := l.Service(relay.TCP).Accept()
	if err != nil {
		t.Fatal(err)
	}
	return workload, gw, func() {
		_ = workload.Close()
		_ = gw.Close()
		stopRelay()
		stopGateway()
	}
}

func TestRelayClosesIdleStreams(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w, gw, stop := memoryPair(t, relay.ClientConfig{IdleTimeout: time.Minute})
		defer stop()
		got := make(chan error, 1)
		go func() {
			_, err := io.ReadAll(gw)
			got <- err
		}()
		// Traffic keeps it open.
		for range 3 {
			time.Sleep(45 * time.Second)
			write(t, w, "tick")
		}
		if d := closedAfter(w); d != time.Minute {
			t.Errorf("closed after %s of silence, want a minute", d)
		}
		if err := <-got; err == nil {
			t.Error("the gateway saw a clean end")
		}
	})
}

// A peer that stops reading blocks the copy; the idle timeout ends that too.
func TestRelayClosesStalledStreams(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w, gw, stop := memoryPair(t, relay.ClientConfig{IdleTimeout: time.Minute})
		defer stop()
		go func() { _, _ = gw.Write([]byte("never read")) }()
		start := time.Now()
		buf := make([]byte, 1)
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		if n, err := w.Read(buf); err == nil {
			t.Errorf("read %d bytes %s after the stall", n, time.Since(start))
		}
	})
}

func TestRelayBoundsStreams(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, client := pki(t)
		dialed := 0
		workload, stop := memoryRelay(t, relay.ClientConfig{
			TLS:              client,
			MaxStreams:       1,
			HandshakeTimeout: time.Minute,
			Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				dialed++
				<-ctx.Done()
				return nil, ctx.Err()
			},
		})
		defer stop()
		first := connect(t, workload)
		synctest.Wait()
		if d := closedAfter(connect(t, workload)); d != 0 {
			t.Errorf("the second connection was held for %s", d)
		}
		if d := closedAfter(first); d != time.Minute {
			t.Errorf("the first was closed after %s", d)
		}
		if dialed != 1 {
			t.Errorf("dialed %d times", dialed)
		}
	})
}

// A token source that waits for its context ends with the handshake timeout.
func TestRelayBoundsTheTokenSource(t *testing.T) {
	t.Parallel()
	_, client := pki(t)
	synctest.Test(t, func(t *testing.T) {
		workload := newPipeListener()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		var logs logBuffer
		go func() {
			defer close(done)
			_ = relay.Run(ctx, relay.ClientConfig{
				Listen: loopback, Ports: []uint16{443}, Gateway: "127.0.0.1:1", TLS: client,
				Logger: logs.logger(),
				Token: func(ctx context.Context) (string, error) {
					<-ctx.Done()
					return "", ctx.Err()
				},
				ListenStream: func(context.Context, string, string) (net.Listener, error) { return workload, nil },
			})
		}()
		if d := closedAfter(connect(t, workload)); d != 10*time.Second {
			t.Errorf("closed after %s, want the default of 10s", d)
		}
		cancel()
		<-done
	})
}
