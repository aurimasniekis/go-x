package dns_test

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/network/dns"
)

// datagrams is a socket in memory, which synctest can drive.
type datagrams struct {
	in     chan []byte
	out    chan []byte
	closed chan struct{}
	once   sync.Once
	// stall, if not nil, holds every WriteTo until it is closed.
	stall chan struct{}
}

func (d *datagrams) ReadFrom(p []byte) (int, net.Addr, error) {
	select {
	case msg := <-d.in:
		return copy(p, msg), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 5000}, nil
	case <-d.closed:
		return 0, nil, net.ErrClosed
	}
}

func (d *datagrams) WriteTo(p []byte, _ net.Addr) (int, error) {
	if d.stall != nil {
		<-d.stall
	}

	d.out <- append([]byte(nil), p...)

	return len(p), nil
}

func (d *datagrams) Close() error {
	d.once.Do(func() { close(d.closed) })

	return nil
}

func (d *datagrams) LocalAddr() net.Addr              { return &net.UDPAddr{} }
func (d *datagrams) SetDeadline(time.Time) error      { return nil }
func (d *datagrams) SetReadDeadline(time.Time) error  { return nil }
func (d *datagrams) SetWriteDeadline(time.Time) error { return nil }

// A UDP query keeps its place in the concurrency limit while its response is
// being delivered, so a stall there cannot pile up goroutines.
func TestStalledDeliveryKeepsPlace(t *testing.T) {
	t.Parallel()

	for _, stalled := range []string{"observer", "write"} {
		t.Run(stalled, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				var limited atomic.Int32

				stall := make(chan struct{})
				pc := &datagrams{in: make(chan []byte), out: make(chan []byte, 3), closed: make(chan struct{})}

				if stalled == "write" {
					pc.stall = stall
				}

				s, err := dns.NewServer(answering(dns.Answer{Kind: dns.NoData}, nil),
					dns.WithConcurrency(1),
					dns.WithObserver(func(e dns.Event) {
						// Limited events come from the reading goroutine.
						if e.Outcome == dns.OutcomeLimited {
							limited.Add(1)
						} else if stalled == "observer" {
							<-stall
						}
					}))
				if err != nil {
					t.Fatal(err)
				}

				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error)

				go func() { done <- s.ServePacket(ctx, pc) }()

				receive := func(id uint16) {
					pc.in <- query{id: id, name: "api.example.test"}.pack(t)

					synctest.Wait()
				}

				receive(1)
				receive(2)

				if got := limited.Load(); got != 1 {
					t.Errorf("%d queries over the limit, want the second", got)
				}

				close(stall)
				synctest.Wait()
				receive(3)

				for _, want := range []uint16{1, 3} {
					if got := unpack(t, <-pc.out).ID; got != want {
						t.Errorf("response %d, want %d", got, want)
					}
				}

				cancel()

				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Errorf("ServePacket: %v", err)
				}
			})
		})
	}
}
