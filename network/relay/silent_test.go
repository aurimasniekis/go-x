package relay_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
)

// memoryPacket is a UDP socket made of channels.
type memoryPacket struct {
	net.PacketConn

	in, out chan []byte
	from    *atomic.Pointer[net.UDPAddr] // the source of what is read
	closed  chan struct{}
	once    *sync.Once
}

func newMemoryPacket() memoryPacket {
	p := memoryPacket{
		in: make(chan []byte), out: make(chan []byte, 1024), from: &atomic.Pointer[net.UDPAddr]{},
		closed: make(chan struct{}), once: &sync.Once{},
	}
	p.from.Store(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 4000})
	return p
}

func (p memoryPacket) ReadFrom(b []byte) (int, net.Addr, error) {
	select {
	case d := <-p.in:
		return copy(b, d), p.from.Load(), nil
	case <-p.closed:
		return 0, nil, net.ErrClosed
	}
}

func (p memoryPacket) WriteTo(b []byte, _ net.Addr) (int, error) {
	select {
	case p.out <- append([]byte(nil), b...):
		return len(b), nil
	case <-p.closed:
		return 0, net.ErrClosed
	}
}

func (p memoryPacket) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

// dnsBubble runs a relay that serves DNS over pipes, and its gateway. It must
// be called in a synctest bubble.
func dnsBubble(t *testing.T, change func(*relay.ClientConfig)) (*relay.Listener, memoryPacket, func()) {
	t.Helper()
	server, client := pki(t)
	client.ServerName = "gateway.test"
	l, inner, stopGateway := memoryGateway(t, server)
	pc := newMemoryPacket()
	c := relay.ClientConfig{
		Listen: loopback, DNS: true, Gateway: "127.0.0.1:1", TLS: client,
		Token:        func(context.Context) (string, error) { return testToken, nil },
		Dial:         func(ctx context.Context, _, _ string) (net.Conn, error) { return inner.dial(ctx) },
		ListenStream: func(context.Context, string, string) (net.Listener, error) { return newPipeListener(), nil },
		ListenPacket: func(context.Context, string, string) (net.PacketConn, error) { return pc, nil },
	}
	if change != nil {
		change(&c)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = relay.Run(ctx, c)
	}()
	return l, pc, func() { cancel(); <-done; stopGateway() }
}

// queryOn returns the next stream of the gateway and the first query on it.
func queryOn(t *testing.T, l *relay.Listener) (*relay.Conn, []byte) {
	t.Helper()
	c := accept(t, l.Service(relay.DNS))
	return c, nextQuery(t, c)
}

func nextQuery(t *testing.T, c net.Conn) []byte {
	t.Helper()
	q, err := readMessage(c)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func reply(t *testing.T, c net.Conn, q []byte) {
	t.Helper()
	q[2] |= 0x80
	if err := writeMessage(c, q); err != nil {
		t.Fatal(err)
	}
}

// answerFor takes the next datagram to the workload and checks its identifier
// and response code.
func answerFor(t *testing.T, pc memoryPacket, id uint16, rcode byte) {
	t.Helper()
	var got []byte
	select {
	case got = <-pc.out:
	case <-time.After(time.Hour):
		t.Fatal("no answer")
	}
	if binary.BigEndian.Uint16(got) != id || got[3]&0x0f != rcode {
		t.Errorf("answer %x, want identifier %d and code %d", got, id, rcode)
	}
}

func nothingMore(t *testing.T, pc memoryPacket) {
	t.Helper()
	synctest.Wait()
	select {
	case got := <-pc.out:
		t.Errorf("unexpected datagram %x", got)
	default:
	}
}

// A gateway that takes queries and never answers costs the stream: the next
// query goes to a new one.
func TestDNSReplacesSilentStream(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, pc, stop := dnsBubble(t, func(c *relay.ClientConfig) { c.HandshakeTimeout = time.Second })
		defer stop()
		pc.in <- dnsQuery(1, 0)
		first, _ := queryOn(t, l)
		ended := make(chan error, 1)
		go func() {
			_, err := io.ReadAll(first) // goes on reading: no write ever blocks
			ended <- err
		}()
		time.Sleep(2 * time.Second)
		pc.in <- dnsQuery(2, 0)
		second, q := queryOn(t, l)
		answerFor(t, pc, 1, 2)
		if err := <-ended; err == nil {
			t.Error("the silent stream ended cleanly")
		}
		reply(t, second, q)
		answerFor(t, pc, 2, 0)

		// The second stream answers, so it stays although query 3 is lost.
		pc.in <- dnsQuery(3, 0)
		nextQuery(t, second)
		pc.in <- dnsQuery(4, 0)
		reply(t, second, nextQuery(t, second))
		answerFor(t, pc, 4, 0)
		time.Sleep(2 * time.Second)
		pc.in <- dnsQuery(5, 0)
		reply(t, second, nextQuery(t, second))
		answerFor(t, pc, 5, 0)
		nothingMore(t, pc)
	})
}

// A gateway that stops reading blocks the write, which is bounded too.
func TestDNSWriteIsBounded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, pc, stop := dnsBubble(t, nil)
		defer stop()
		pc.in <- dnsQuery(1, 0)
		first := accept(t, l.Service(relay.DNS))
		if _, err := first.Write(nil); err != nil { // accepts, reads nothing
			t.Fatal(err)
		}
		start := time.Now()
		second, q := queryOn(t, l)
		if d := time.Since(start); d != 10*time.Second {
			t.Errorf("replaced after %s, want 10s", d)
		}
		reply(t, second, q)
		answerFor(t, pc, 1, 0)
	})
}

func TestDNSAnswersOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, pc, stop := dnsBubble(t, nil)
		defer stop()
		pc.in <- dnsQuery(1, 0)
		c, q := queryOn(t, l)
		reply(t, c, q)
		reply(t, c, q)
		answerFor(t, pc, 1, 0)
		nothingMore(t, pc)
	})
}

// Queries on a stream that is lost are answered at once, and take no place
// from those that follow.
func TestDNSLostStreamFreesItsQueries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, pc, stop := dnsBubble(t, nil)
		defer stop()
		const inFlight = 512
		start := time.Now()
		pc.in <- dnsQuery(0, 0)
		first, _ := queryOn(t, l)
		for i := 1; i < inFlight; i++ {
			pc.in <- dnsQuery(uint16(i), 0)
			nextQuery(t, first)
		}
		synctest.Wait() // the last write has returned
		_ = first.Close()
		for range inFlight {
			if got := <-pc.out; got[3]&0x0f != 2 {
				t.Fatalf("answer %x, want SERVFAIL", got)
			}
		}
		pc.in <- dnsQuery(9999, 0)
		second, q := queryOn(t, l)
		reply(t, second, q)
		answerFor(t, pc, 9999, 0)
		if d := time.Since(start); d != 0 {
			t.Errorf("took %s", d)
		}
	})
}

// When no stream can be had, the query and all that wait behind it are answered
// with SERVFAIL, after one attempt.
func TestDNSFailsQueuedQueries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var dials atomic.Int64
		release := make(chan struct{})
		_, pc, stop := dnsBubble(t, func(c *relay.ClientConfig) {
			c.Dial = func(context.Context, string, string) (net.Conn, error) {
				dials.Add(1)
				<-release
				return nil, errors.New("no route")
			}
		})
		defer stop()
		for i := range 5 {
			pc.in <- dnsQuery(uint16(i), 0)
		}
		synctest.Wait()
		close(release)
		for i := range 5 {
			answerFor(t, pc, uint16(i), 2)
		}
		if n := dials.Load(); n != 1 {
			t.Errorf("dialed %d times", n)
		}
	})
}

func TestDNSStreamIsRenewed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var tokens atomic.Int64
		l, pc, stop := dnsBubble(t, func(c *relay.ClientConfig) {
			c.Token = func(context.Context) (string, error) { tokens.Add(1); return testToken, nil }
		})
		defer stop()
		pc.in <- dnsQuery(1, 0)
		first, q := queryOn(t, l)
		reply(t, first, q)
		answerFor(t, pc, 1, 0)

		time.Sleep(5*time.Minute - time.Second)
		pc.in <- dnsQuery(2, 0)
		q2 := nextQuery(t, first)
		pc.in <- dnsQuery(3, 0)
		nextQuery(t, first) // never answered
		time.Sleep(2 * time.Second)

		// Past its age: a new stream and token, while answers are still due.
		pc.in <- dnsQuery(4, 0)
		second, q4 := queryOn(t, l)
		if n := tokens.Load(); n != 2 {
			t.Errorf("%d tokens, want 2", n)
		}
		reply(t, second, q4)
		answerFor(t, pc, 4, 0)
		reply(t, first, q2)
		answerFor(t, pc, 2, 0)
		start := time.Now()
		answerFor(t, pc, 3, 2) // given up after the handshake timeout
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("SERVFAIL after %s", d)
		}
		nothingMore(t, pc)

		// With nothing due the old stream ends at once, and in order.
		ended := make(chan error, 1)
		go func() {
			_, err := io.ReadAll(second)
			ended <- err
		}()
		time.Sleep(5 * time.Minute)
		if err := <-ended; err != nil {
			t.Errorf("the replaced stream ended with %v", err)
		}
	})
}

// A stream that has given its last due answer is closed without waiting.
func TestDNSRetiredStreamEndsWithItsLastAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, pc, stop := dnsBubble(t, func(c *relay.ClientConfig) { c.DNSStreamAge = time.Minute })
		defer stop()
		pc.in <- dnsQuery(1, 0)
		first, q := queryOn(t, l)
		time.Sleep(time.Minute + time.Second)
		start := time.Now()
		reply(t, first, q)
		answerFor(t, pc, 1, 0)
		if _, err := io.ReadAll(first); err != nil || time.Since(start) != 0 {
			t.Errorf("ended after %s with %v", time.Since(start), err)
		}
	})
}

func TestDNSRefusedTokenStopsAnswers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var revoked atomic.Bool
		l, pc, stop := dnsBubble(t, func(c *relay.ClientConfig) {
			c.DNSStreamAge = time.Minute
			c.Token = func(context.Context) (string, error) {
				if revoked.Load() {
					return "", errors.New("revoked")
				}
				return testToken, nil
			}
		})
		defer stop()
		pc.in <- dnsQuery(1, 0)
		first, q := queryOn(t, l)
		revoked.Store(true)
		time.Sleep(time.Minute + time.Second)
		start := time.Now()
		pc.in <- dnsQuery(2, 0)
		// Both the old query and the new one get SERVFAIL.
		got := map[byte]byte{}
		for range 2 {
			a := <-pc.out
			got[a[1]] = a[3] & 0x0f
		}
		if got[1] != 2 || got[2] != 2 || time.Since(start) != 0 {
			t.Errorf("answers %v after %s", got, time.Since(start))
		}
		// An answer that comes now goes nowhere.
		q[2] |= 0x80
		_ = writeMessage(first, q)
		nothingMore(t, pc)
	})
}

// The relay reads answers while its own queries wait for the gateway to take
// them, so that a gateway that stops reading a busy connection can go on
// writing to it.
func TestDNSAnswersAreReadWhileAQueryWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, pc, stop := dnsBubble(t, nil)
		defer stop()
		const first = 40
		var queries [][]byte
		var c *relay.Conn
		for i := range first {
			pc.in <- dnsQuery(uint16(i), 0)
			if c == nil {
				c = accept(t, l.Service(relay.DNS))
			}
			queries = append(queries, nextQuery(t, c))
		}
		pc.in <- dnsQuery(first, 0) // its write blocks: nobody reads
		synctest.Wait()
		start := time.Now()
		for _, q := range queries {
			reply(t, c, q) // a pipe: this returns only if the relay reads
		}
		for i := range first {
			answerFor(t, pc, uint16(i), 0)
		}
		if d := time.Since(start); d != 0 {
			t.Errorf("took %s", d)
		}
		reply(t, c, nextQuery(t, c))
		answerFor(t, pc, first, 0)
	})
}

// A query there is no room for is answered with SERVFAIL at once.
func TestDNSFullQueueAnswersServerFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		_, pc, stop := dnsBubble(t, func(c *relay.ClientConfig) {
			c.Dial = func(context.Context, string, string) (net.Conn, error) {
				<-release
				return nil, errors.New("no route")
			}
		})
		defer stop()
		const queued = 64
		// One is being sent and 64 wait; the rest find no room.
		for i := range 1 + queued {
			pc.in <- dnsQuery(uint16(i), 0)
			synctest.Wait()
		}
		nothingMore(t, pc)
		start := time.Now()
		pc.in <- dnsQuery(1000, 0)
		answerFor(t, pc, 1000, 2)
		if d := time.Since(start); d != 0 {
			t.Errorf("answered after %s", d)
		}
		close(release)
		for i := range 1 + queued {
			answerFor(t, pc, uint16(i), 2)
		}
	})
}

func TestDNSTooManyInFlightAnswersServerFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, pc, stop := dnsBubble(t, nil)
		defer stop()
		var c *relay.Conn
		for i := range 512 {
			pc.in <- dnsQuery(uint16(i), 0)
			if c == nil {
				c = accept(t, l.Service(relay.DNS))
			}
			nextQuery(t, c)
		}
		start := time.Now()
		pc.in <- dnsQuery(1000, 0)
		answerFor(t, pc, 1000, 2)
		if d := time.Since(start); d != 0 {
			t.Errorf("answered after %s", d)
		}
	})
}

func TestDatagramFromOutsideIsDropped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var dials atomic.Int64
		_, pc, stop := dnsBubble(t, func(c *relay.ClientConfig) {
			c.Sources = []netip.Prefix{netip.MustParsePrefix("10.5.0.0/16")}
			c.Dial = func(context.Context, string, string) (net.Conn, error) {
				dials.Add(1)
				return nil, errors.New("no gateway")
			}
		})
		defer stop()
		pc.from.Store(&net.UDPAddr{IP: net.IPv4(10, 99, 0, 9), Port: 5555})
		pc.in <- dnsQuery(1, 0)
		nothingMore(t, pc) // not even SERVFAIL
		if n := dials.Load(); n != 0 {
			t.Errorf("dialed %d times", n)
		}
		pc.from.Store(&net.UDPAddr{IP: net.IPv4(10, 5, 1, 1), Port: 5555})
		pc.in <- dnsQuery(2, 0)
		answerFor(t, pc, 2, 2)
	})
}
