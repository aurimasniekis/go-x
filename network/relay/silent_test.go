package relay_test

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
)

// memoryPacket is a UDP socket made of channels.
type memoryPacket struct {
	net.PacketConn

	in, out chan []byte
	closed  chan struct{}
	once    *sync.Once
}

func (p memoryPacket) ReadFrom(b []byte) (int, net.Addr, error) {
	select {
	case d := <-p.in:
		return copy(b, d), &net.UDPAddr{}, nil
	case <-p.closed:
		return 0, nil, net.ErrClosed
	}
}

func (p memoryPacket) WriteTo(b []byte, _ net.Addr) (int, error) {
	p.out <- append([]byte(nil), b...)
	return len(b), nil
}

func (p memoryPacket) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

// A gateway that takes queries and never answers costs the stream: the next
// query goes to a new one. A query lost with an old stream costs no other.
func TestDNSReplacesSilentStream(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	client.ServerName = "gateway.test"
	synctest.Test(t, func(t *testing.T) {
		l, inner, stopGateway := memoryGateway(t, server)
		defer stopGateway()
		pc := memoryPacket{in: make(chan []byte), out: make(chan []byte, 8), closed: make(chan struct{}), once: &sync.Once{}}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = relay.Run(ctx, relay.ClientConfig{
				Listen: loopback, DNS: true, Gateway: "127.0.0.1:1", TLS: client, HandshakeTimeout: time.Second,
				Token:        func(context.Context) (string, error) { return testToken, nil },
				Dial:         func(ctx context.Context, _, _ string) (net.Conn, error) { return inner.dial(ctx) },
				ListenStream: func(context.Context, string, string) (net.Listener, error) { return newPipeListener(), nil },
				ListenPacket: func(context.Context, string, string) (net.PacketConn, error) { return pc, nil },
			})
		}()
		defer func() { cancel(); <-done }()

		next := func() *relay.Conn {
			c := accept(t, l.Service(relay.DNS))
			if _, err := readMessage(c); err != nil {
				t.Fatal(err)
			}
			return c
		}
		pc.in <- dnsQuery(1, 0)
		first := next()

		time.Sleep(2 * time.Second)
		pc.in <- dnsQuery(2, 0)
		second := next()
		if _, err := io.ReadAll(first); err == nil {
			t.Error("the silent stream ended cleanly")
		}

		// The second stream answers, so it stays although query 3 is lost.
		q := dnsQuery(3, 0)
		pc.in <- q
		if _, err := readMessage(second); err != nil {
			t.Fatal(err)
		}
		go answerDNS(second, 0)
		pc.in <- dnsQuery(4, 0)
		<-pc.out
		time.Sleep(2 * time.Second)
		pc.in <- dnsQuery(5, 0)
		if got := <-pc.out; got[1] != 5 {
			t.Errorf("answer %x", got)
		}
	})
}
