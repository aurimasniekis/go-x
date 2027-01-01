package dns_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/aurimasniekis/go-x/network/dns"
)

// pipes is a listener for connections in memory, which synctest can drive.
type pipes struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
	// fail is returned by Accept first, one by one.
	fail []error
}

func newPipes(fail ...error) *pipes {
	return &pipes{conns: make(chan net.Conn), closed: make(chan struct{}), fail: fail}
}

func (p *pipes) Accept() (net.Conn, error) {
	if len(p.fail) > 0 {
		err := p.fail[0]
		p.fail = p.fail[1:]

		return nil, err
	}

	select {
	case c := <-p.conns:
		return c, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *pipes) Close() error {
	p.once.Do(func() { close(p.closed) })

	return nil
}

func (p *pipes) Addr() net.Addr { return &net.TCPAddr{} }

func (p *pipes) dial() net.Conn {
	client, srv := net.Pipe()
	p.conns <- srv

	return client
}

// serve runs s on p until the returned function is called.
func serve(t *testing.T, p *pipes, h dns.Handler, opts ...dns.Option) (stop func()) {
	t.Helper()

	s, err := dns.NewServer(h, opts...)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)

	go func() { done <- s.Serve(ctx, p) }()

	return func() {
		cancel()

		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Serve: %v", err)
		}
	}
}

// frame prefixes a message with its length. Writes to a pipe are synchronous,
// so a test writes a frame in one call.
func frame(msg []byte) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(msg))), msg...)
}

func TestIdleTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		p := newPipes()
		stop := serve(t, p, answering(dns.Answer{Kind: dns.NoData}, nil), dns.WithIdleTimeout(time.Minute))

		defer stop()

		for name, sent := range map[string][]byte{"silent": nil, "half a query": {0, 40, 1, 2, 3}} {
			c := p.dial()
			begin := time.Now()

			if len(sent) > 0 {
				if _, err := c.Write(sent); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
				t.Errorf("%s: %v", name, err)
			}

			if got := time.Since(begin); got != time.Minute {
				t.Errorf("%s: closed after %v", name, got)
			}
		}
	})
}

func TestAnswerAfterIdleTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		p := newPipes()
		h := dns.HandlerFunc(func(context.Context, dns.Query) (dns.Answer, error) {
			time.Sleep(3 * time.Second)

			return dns.Answer{Kind: dns.NoData}, nil
		})
		stop := serve(t, p, h, dns.WithIdleTimeout(time.Second))

		defer stop()

		c := p.dial()
		if _, err := c.Write(frame(query{id: 5, name: "api.example.test"}.pack(t))); err != nil {
			t.Fatal(err)
		}

		b, err := io.ReadAll(c)
		if err != nil || len(b) < 2 || unpack(t, b[2:]).ID != 5 {
			t.Errorf("read %d bytes, %v", len(b), err)
		}
	})
}

// sendFrame writes a query as one frame.
func sendFrame(t *testing.T, c net.Conn, id uint16) {
	t.Helper()

	if _, err := c.Write(frame(query{id: id, name: "api.example.test"}.pack(t))); err != nil {
		t.Fatal(err)
	}
}

// readFrame returns the next response of c.
func readFrame(t *testing.T, c net.Conn) dnsmessage.Message {
	t.Helper()

	return unpack(t, read(t, c))
}

func TestClientThatDoesNotRead(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		p := newPipes()
		stop := serve(t, p, answering(dns.Answer{Kind: dns.NoData}, nil))

		defer stop()

		c := p.dial()
		sendFrame(t, c, 5)
		time.Sleep(dns.DefaultWriteTimeout)
		synctest.Wait()

		if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("connection still open: %v", err)
		}
	})
}

// A client that sends and never reads holds no place in the concurrency limit.
func TestClientThatDoesNotReadBlocksNobodyElse(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		p := newPipes()
		stop := serve(t, p, answering(dns.Answer{Kind: dns.NoData}, nil),
			dns.WithConcurrency(1), dns.WithWriteTimeout(time.Hour))

		defer stop()

		stuck := p.dial()
		defer func() { _ = stuck.Close() }()

		for id := range uint16(3) {
			sendFrame(t, stuck, id)
			synctest.Wait()
		}

		other := p.dial()
		defer func() { _ = other.Close() }()

		sendFrame(t, other, 9)

		if m := readFrame(t, other); m.RCode != dnsmessage.RCodeSuccess {
			t.Errorf("other client: rcode %v", m.RCode)
		}
	})
}

func TestPendingResponsesOfOneConnection(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32

		p := newPipes()
		stop := serve(t, p, dns.HandlerFunc(func(context.Context, dns.Query) (dns.Answer, error) {
			calls.Add(1)

			return dns.Answer{Kind: dns.NoData}, nil
		}), dns.WithWriteTimeout(time.Hour))

		defer stop()

		c := p.dial()
		defer func() { _ = c.Close() }()

		for id := range uint16(32) {
			sendFrame(t, c, id)
		}

		// The next query is not read until a response has been taken.
		written := make(chan struct{})

		last := frame(query{id: 32, name: "api.example.test"}.pack(t))

		go func() {
			defer close(written)

			if _, err := c.Write(last); err != nil {
				t.Error(err)
			}
		}()

		synctest.Wait()

		select {
		case <-written:
			t.Error("a query beyond the cap was read")
		default:
		}

		for range 33 {
			readFrame(t, c)
		}

		<-written

		if got := calls.Load(); got != 33 {
			t.Errorf("%d calls", got)
		}
	})
}

// A message that never reaches the handler gives its place among the pending
// queries of the connection back.
func TestRefusedQueriesKeepNoPlace(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		p := newPipes()
		stop := serve(t, p, answering(dns.Answer{Kind: dns.NoData}, nil))

		defer stop()

		c := p.dial()
		defer func() { _ = c.Close() }()

		// One more than a connection may have pending.
		for id := range uint16(33) {
			if _, err := c.Write(frame(query{id: id, name: "single"}.pack(t))); err != nil {
				t.Fatal(err)
			}

			if m := readFrame(t, c); m.RCode != dnsmessage.RCodeRefused {
				t.Fatalf("query %d: rcode %v", id, m.RCode)
			}
		}

		sendFrame(t, c, 40)

		if m := readFrame(t, c); m.ID != 40 || m.RCode != dnsmessage.RCodeSuccess {
			t.Errorf("response %d: rcode %v", m.ID, m.RCode)
		}
	})
}

func TestCancelEndsRateLimitPause(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var limited atomic.Int32

		p := newPipes()
		stop := serve(t, p, answering(dns.Answer{Kind: dns.NoData}, nil),
			dns.WithRateLimit(1e-6, 1),
			dns.WithObserver(func(e dns.Event) {
				if e.Outcome == dns.OutcomeLimited {
					limited.Add(1)
				}
			}))

		c := p.dial()
		defer func() { _ = c.Close() }()

		sendFrame(t, c, 1)
		readFrame(t, c)
		sendFrame(t, c, 2)
		synctest.Wait()

		begin := time.Now()

		stop()

		if got := time.Since(begin); got != 0 {
			t.Errorf("stopping took %v", got)
		}

		if got := limited.Load(); got != 0 {
			t.Errorf("%d limited events at shutdown", got)
		}
	})
}

func TestStreamOverRateLimit(t *testing.T) {
	t.Parallel()

	t.Run("waits", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			p := newPipes()
			stop := serve(t, p, answering(dns.Answer{Kind: dns.NoData}, nil), dns.WithRateLimit(1, 1))

			defer stop()

			c := p.dial()
			defer func() { _ = c.Close() }()

			begin := time.Now()

			for id := range uint16(3) {
				sendFrame(t, c, id)

				if m := readFrame(t, c); m.ID != id || m.RCode != dnsmessage.RCodeSuccess {
					t.Errorf("response %d: rcode %v", m.ID, m.RCode)
				}
			}

			if got := time.Since(begin); got != 2*time.Second {
				t.Errorf("three queries at one a second took %v", got)
			}
		})
	})

	t.Run("no longer than the idle timeout", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var limited atomic.Int32

			p := newPipes()
			stop := serve(t, p, answering(dns.Answer{Kind: dns.NoData}, nil),
				dns.WithRateLimit(1e-6, 1), dns.WithIdleTimeout(time.Minute),
				dns.WithObserver(func(e dns.Event) {
					if e.Outcome == dns.OutcomeLimited {
						limited.Add(1)
					}
				}))

			defer stop()

			c := p.dial()
			sendFrame(t, c, 1)
			readFrame(t, c)

			begin := time.Now()

			sendFrame(t, c, 2)

			if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
				t.Errorf("read: %v", err)
			}

			if got := time.Since(begin); got != time.Minute || limited.Load() != 1 {
				t.Errorf("closed after %v with %d events", got, limited.Load())
			}
		})
	})
}

func TestConnectionPlaceIsReturned(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		p := newPipes()
		stop := serve(t, p, answering(dns.Answer{Kind: dns.NoData}, nil), dns.WithMaxConns(1))

		defer stop()

		for id := range uint16(3) {
			c := p.dial()
			sendFrame(t, c, id)
			readFrame(t, c)

			_ = c.Close()

			synctest.Wait()
		}
	})
}

// mapped is a connection as a dual-stack listener gives it: IPv4 addresses in
// their IPv6 form.
type mapped struct{ net.Conn }

func (mapped) LocalAddr() net.Addr { return &net.TCPAddr{IP: net.ParseIP("::ffff:10.0.0.1"), Port: 53} }

func (mapped) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("::ffff:10.0.0.2"), Port: 5000}
}

func TestMappedAddresses(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		got := make(chan dns.Query, 1)
		p := newPipes()
		stop := serve(t, p, dns.HandlerFunc(func(_ context.Context, q dns.Query) (dns.Answer, error) {
			got <- q

			return dns.Answer{Kind: dns.NoData}, nil
		}))

		defer stop()

		client, srv := net.Pipe()
		defer func() { _ = client.Close() }()

		p.conns <- mapped{srv}

		sendFrame(t, client, 1)
		readFrame(t, client)

		if q := <-got; q.Local.String() != "10.0.0.1:53" || q.Remote.String() != "10.0.0.2:5000" {
			t.Errorf("local %v, remote %v", q.Local, q.Remote)
		}
	})
}

func TestAcceptOutOfFiles(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		p := newPipes(syscall.EMFILE, syscall.ENFILE)
		stop := serve(t, p, answering(dns.Answer{Kind: dns.NoData}, nil))

		defer stop()

		begin := time.Now()
		c := p.dial()

		if got := time.Since(begin); got != 200*time.Millisecond {
			t.Errorf("accepted after %v", got)
		}

		_ = c.Close()
	})
}

func TestCancelClosesConnections(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h, entered, _ := blocking()
		p := newPipes()
		stop := serve(t, p, h)
		idle, busy := p.dial(), p.dial()

		if _, err := busy.Write(frame(query{id: 1, name: "slow.example.test"}.pack(t))); err != nil {
			t.Fatal(err)
		}

		<-entered

		begin := time.Now()

		stop()

		for name, c := range map[string]net.Conn{"idle": idle, "busy": busy} {
			if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
				t.Errorf("%s connection: %v", name, err)
			}
		}

		if got := time.Since(begin); got != 0 {
			t.Errorf("stopping took %v", got)
		}

		if _, err := p.Accept(); !errors.Is(err, net.ErrClosed) {
			t.Errorf("listener not closed: %v", err)
		}
	})
}
