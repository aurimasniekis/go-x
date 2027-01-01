package relay

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"slices"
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
	// failure is the answer to give if the stream is lost.
	failure []byte
}

// dnsStream is one stream to the gateway. Its fields below mu of the
// multiplexer are guarded by it.
type dnsStream struct {
	*stream

	dead    bool
	answers uint64
	// retired: too old for new queries, kept for the answers still due.
	retired    bool
	age, grace *time.Timer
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
	streams map[*dnsStream]struct{} // those not dropped
}

func newMux(c *client, pc net.PacketConn) *mux {
	return &mux{
		c: c, pc: pc, local: netip.AddrPortFrom(c.Listen, dnsPort),
		pending: map[uint16]query{}, streams: map[*dnsStream]struct{}{},
	}
}

// serveUDP relays DNS over UDP until the socket is closed.
func (c *client) serveUDP(ctx context.Context, pc net.PacketConn) error {
	m := newMux(c, pc)
	queue := make(chan datagram, queuedUDP)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m.wg.Go(func() { m.send(ctx, queue) })
	err := m.receive(ctx, queue)
	cancel()
	m.wg.Wait()
	return err
}

// receive takes queries from the socket. It never waits for the gateway: a
// query that finds the queue full is answered with SERVFAIL at once.
func (m *mux) receive(ctx context.Context, queue chan<- datagram) error {
	buf := make([]byte, maxQuery+1)
	failures := 0
	for {
		n, from0, err := m.pc.ReadFrom(buf)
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
		if !from(m.c.allowed, from0) {
			// Not answered: the source may be forged.
			m.c.warn.warn("relay: datagram from outside the listen network dropped", "remote", from0)
			continue
		}
		if n < dnsHeader || n > maxQuery || buf[2]&flagResponse != 0 {
			continue
		}
		d := datagram{from: from0, msg: append([]byte(nil), buf[:n]...)}
		select {
		case queue <- d:
		default:
			m.fail(d)
		}
	}
}

// send writes queued queries to the stream, opening it when needed.
func (m *mux) send(ctx context.Context, queue <-chan datagram) {
	defer m.dropAll()
	for {
		select {
		case <-ctx.Done():
			return
		case d := <-queue:
			if err := m.forward(ctx, d); err != nil {
				m.c.warn.warn("relay: DNS query not sent", "error", err)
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
			m.fail(d) // too many in flight
			return nil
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

// stream returns the stream for new queries, opening one if there is none. A
// gateway that does not give one gets no more answers through: the streams
// still waiting for answers are dropped.
func (m *mux) stream(ctx context.Context) (*dnsStream, error) {
	m.expire()
	m.mu.Lock()
	s := m.current
	m.mu.Unlock()
	if s != nil {
		return s, nil
	}
	g, err := m.c.open(ctx, DNS, m.local, nil)
	if err != nil {
		m.dropAll()
		return nil, err
	}
	s = &dnsStream{stream: g}
	m.mu.Lock()
	m.current = s
	m.streams[s] = struct{}{}
	s.age = time.AfterFunc(m.c.DNSStreamAge, func() { m.retire(s) })
	m.mu.Unlock()
	m.wg.Go(func() { m.read(s) })
	return s, nil
}

// retire takes s out of use for new queries. The answers due on it have the
// handshake timeout to arrive.
func (m *mux) retire(s *dnsStream) {
	m.mu.Lock()
	if s.dead {
		m.mu.Unlock()
		return
	}
	s.retired = true
	if m.current == s {
		m.current = nil
	}
	waiting := m.waiting(s)
	if waiting {
		s.grace = time.AfterFunc(m.c.HandshakeTimeout, func() { m.drop(s) })
	}
	m.mu.Unlock()
	if !waiting {
		m.drop(s)
	}
}

// waiting reports whether a query is due an answer on s. m.mu is held.
func (m *mux) waiting(s *dnsStream) bool {
	for _, q := range m.pending {
		if q.on == s {
			return true
		}
	}
	return false
}

// drop closes s and answers the queries waiting on it with SERVFAIL.
func (m *mux) drop(s *dnsStream) {
	m.mu.Lock()
	if s.dead {
		m.mu.Unlock()
		return
	}
	s.dead = true
	delete(m.streams, s)
	if m.current == s {
		m.current = nil
	}
	s.age.Stop()
	if s.grace != nil {
		s.grace.Stop()
	}
	var lost []query
	for id, q := range m.pending {
		if q.on == s {
			delete(m.pending, id)
			lost = append(lost, q)
		}
	}
	m.mu.Unlock()
	// A retired stream that has given every answer ends in order.
	if s.retired && len(lost) == 0 {
		s.close()
	} else {
		s.abort()
	}
	for _, q := range lost {
		_, _ = m.pc.WriteTo(q.failure, q.from)
	}
}

func (m *mux) dropAll() {
	m.mu.Lock()
	all := slices.Collect(maps.Keys(m.streams))
	m.mu.Unlock()
	for _, s := range all {
		m.drop(s)
	}
}

// expire forgets queries older than the handshake timeout. A stream that has
// said nothing since such a query was sent to it is taken for silent and
// dropped. What waits on a retired stream is left to drop.
func (m *mux) expire() {
	now := time.Now()
	var silent *dnsStream
	m.mu.Lock()
	for id, q := range m.pending {
		if now.Sub(q.sent) < m.c.HandshakeTimeout || q.on.retired {
			continue
		}
		if q.on == m.current && q.on.answers == q.answered {
			// Left in place, to be answered by drop.
			silent = q.on
			continue
		}
		delete(m.pending, id)
	}
	m.mu.Unlock()
	if silent != nil {
		m.drop(silent)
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
		on: s, answered: s.answers, failure: serverFailure(d.msg),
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
		q, ok, last := m.answered(s, binary.BigEndian.Uint16(msg))
		if !ok {
			continue
		}
		binary.BigEndian.PutUint16(msg, q.id)
		if len(msg) > q.limit {
			msg = truncated(msg)
		}
		_, _ = m.pc.WriteTo(msg, q.from)
		if last {
			return
		}
	}
}

// answered takes the query that an answer on s belongs to, and reports whether
// it was the last one due on a retired stream.
func (m *mux) answered(s *dnsStream, id uint16) (q query, ok, last bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	q, ok = m.pending[id]
	if !ok || q.on != s {
		return query{}, false, false
	}
	delete(m.pending, id)
	s.answers++
	return q, true, s.retired && !m.waiting(s)
}
