package dns_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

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

func TestClientThatDoesNotRead(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		p := newPipes()
		stop := serve(t, p, answering(dns.Answer{Kind: dns.NoData}, nil), dns.WithIdleTimeout(time.Minute))

		defer stop()

		c := p.dial()
		msg := frame(query{id: 5, name: "api.example.test"}.pack(t))

		for range 3 {
			if _, err := c.Write(msg); err != nil {
				t.Fatal(err)
			}
		}

		time.Sleep(2 * time.Minute)
		synctest.Wait()

		if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("connection still open: %v", err)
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
