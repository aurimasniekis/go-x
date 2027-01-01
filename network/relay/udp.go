package relay

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"
)

const (
	maxQuery    = 4096 // largest datagram taken from a workload
	maxInFlight = 512  // queries waiting for an answer
	queuedUDP   = 64   // datagrams waiting to be sent
)

type datagram struct {
	from net.Addr
	msg  []byte
}

type query struct {
	from  net.Addr
	id    uint16 // the client's
	limit int
	sent  time.Time
	// on is the stream the query went to, after answered answers on it.
	on       *dnsStream
	answered uint64
}

// dnsStream is one stream to the gateway. Its fields below mu of the
// multiplexer are guarded by it.
type dnsStream struct {
	*stream

	dead    bool
	answers uint64
}

// mux turns the datagrams of a UDP socket into messages on one stream. Query
// identifiers are replaced by its own, so that clients cannot collide.
type mux struct {
	c     *client
	pc    net.PacketConn
	local netip.AddrPort
	wg    sync.WaitGroup

	mu      sync.Mutex
	pending map[uint16]query
	next    uint16
	current *dnsStream
}

// serveUDP relays DNS over UDP until the socket is closed.
func (c *client) serveUDP(ctx context.Context, pc net.PacketConn) error {
	m := &mux{c: c, pc: pc, local: netip.AddrPortFrom(c.Listen, dnsPort), pending: map[uint16]query{}}
	queue := make(chan datagram, queuedUDP)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m.wg.Go(func() { m.send(ctx, queue) })
	err := m.receive(ctx, queue)
	cancel()
	m.wg.Wait()
	return err
}

// receive takes queries from the socket. It never blocks on the gateway: a
// datagram that finds the queue full is dropped, and its client asks again.
func (m *mux) receive(ctx context.Context, queue chan<- datagram) error {
	buf := make([]byte, maxQuery+1)
	failures := 0
	for {
		n, from, err := m.pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return fmt.Errorf("relay: read UDP: %w", err)
			}
			failures++
			select {
			case <-ctx.Done():
			case <-time.After(acceptRetry(failures)):
			}
			continue
		}
		failures = 0
		if n < dnsHeader || n > maxQuery || buf[2]&flagResponse != 0 {
			continue
		}
		select {
		case queue <- datagram{from: from, msg: append([]byte(nil), buf[:n]...)}:
		default:
		}
	}
}

// send writes queued queries to the stream, opening it when needed.
func (m *mux) send(ctx context.Context, queue <-chan datagram) {
	defer m.drop(nil)
	for {
		select {
		case <-ctx.Done():
			return
		case d := <-queue:
			if err := m.forward(ctx, d); err != nil {
				m.c.Logger.WarnContext(ctx, "relay: DNS query not sent", "error", err)
				m.fail(d)
				// The others have waited as long; their clients ask again.
				for range len(queue) {
					m.fail(<-queue)
				}
			}
		}
	}
}

func (m *mux) fail(d datagram) { _, _ = m.pc.WriteTo(serverFailure(d.msg), d.from) }

// forward sends one query. A stream that has broken since its last use is
// replaced once.
func (m *mux) forward(ctx context.Context, d datagram) error {
	var err error
	for range 2 {
		var s *dnsStream
		if s, err = m.stream(ctx); err != nil {
			return err
		}
		id, ok := m.register(d, s)
		if !ok {
			return nil // too many in flight: dropped
		}
		msg := binary.BigEndian.AppendUint16(make([]byte, 0, 2+len(d.msg)), uint16(len(d.msg)))
		msg = append(msg, d.msg...)
		binary.BigEndian.PutUint16(msg[2:], id)
		_ = s.SetWriteDeadline(time.Now().Add(m.c.HandshakeTimeout))
		if _, err = s.Write(msg); err == nil {
			return nil
		}
		m.mu.Lock()
		delete(m.pending, id)
		m.mu.Unlock()
		m.drop(s)
	}
	return fmt.Errorf("relay: send DNS query: %w", err)
}

// stream returns the open stream or opens one.
func (m *mux) stream(ctx context.Context) (*dnsStream, error) {
	m.expire()
	m.mu.Lock()
	s := m.current
	m.mu.Unlock()
	if s != nil {
		return s, nil
	}
	g, err := m.c.open(ctx, DNS, m.local)
	if err != nil {
		return nil, err
	}
	s = &dnsStream{stream: g}
	m.mu.Lock()
	m.current = s
	m.mu.Unlock()
	m.wg.Go(func() { m.read(s) })
	return s, nil
}

// drop cuts s, or the current stream if s is nil.
func (m *mux) drop(s *dnsStream) {
	m.mu.Lock()
	if s == nil {
		s = m.current
	}
	if s == nil || s.dead {
		m.mu.Unlock()
		return
	}
	s.dead = true
	if m.current == s {
		m.current = nil
	}
	m.mu.Unlock()
	s.abort()
}

// expire forgets queries older than the handshake timeout. A stream that has
// said nothing since such a query was sent to it is taken for silent and
// dropped.
func (m *mux) expire() {
	now := time.Now()
	silent := false
	m.mu.Lock()
	for id, q := range m.pending {
		if now.Sub(q.sent) < m.c.HandshakeTimeout {
			continue
		}
		delete(m.pending, id)
		if q.on == m.current && q.on.answers == q.answered {
			silent = true
		}
	}
	m.mu.Unlock()
	if silent {
		m.drop(nil)
	}
}

// register remembers where the answer has to go and picks the identifier.
func (m *mux) register(d datagram, s *dnsStream) (uint16, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.pending) >= maxInFlight {
		return 0, false
	}
	for {
		m.next++
		if _, used := m.pending[m.next]; !used {
			break
		}
	}
	m.pending[m.next] = query{
		from: d.from, id: binary.BigEndian.Uint16(d.msg), limit: udpLimit(d.msg), sent: time.Now(),
		on: s, answered: s.answers,
	}
	return m.next, true
}

// read passes answers from s back to the clients until s ends.
func (m *mux) read(s *dnsStream) {
	defer m.drop(s)
	var size [2]byte
	for {
		if _, err := io.ReadFull(s, size[:]); err != nil {
			return
		}
		msg := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(s, msg); err != nil || len(msg) < dnsHeader {
			return
		}
		id := binary.BigEndian.Uint16(msg)
		m.mu.Lock()
		q, ok := m.pending[id]
		delete(m.pending, id)
		s.answers++
		m.mu.Unlock()
		if !ok {
			continue
		}
		binary.BigEndian.PutUint16(msg, q.id)
		if len(msg) > q.limit {
			msg = truncated(msg)
		}
		_, _ = m.pc.WriteTo(msg, q.from)
	}
}
