package dns

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	// acceptPause is how long Serve waits when the process is out of files.
	acceptPause = 100 * time.Millisecond
	// maxPending is how many queries of one connection may be without their
	// response written before the connection is no longer read.
	maxPending = 32
)

// Server serves DNS over UDP and TCP. It is safe for concurrent use and must be
// created with [NewServer].
type Server struct {
	handler     Handler
	observer    func(Event)
	now         func() time.Time
	rate        float64
	burst       int
	concurrency int
	maxConns    int
	idle        time.Duration
	writeWait   time.Duration
	timeout     time.Duration
}

// NewServer returns a Server that asks h. It returns [ErrNoHandler] if h is nil
// and [ErrInvalidOption] for an option value out of range.
func NewServer(h Handler, opts ...Option) (*Server, error) {
	if h == nil {
		return nil, ErrNoHandler
	}

	s := &Server{
		handler:     h,
		now:         time.Now,
		rate:        DefaultRate,
		burst:       DefaultBurst,
		concurrency: DefaultConcurrency,
		maxConns:    DefaultMaxConns,
		idle:        DefaultIdleTimeout,
		writeWait:   DefaultWriteTimeout,
		timeout:     DefaultTimeout,
	}

	for _, opt := range opts {
		if err := opt(s); err != nil {
			return nil, err
		}
	}

	return s, nil
}

// ServePacket answers the queries that arrive on pc, such as a UDP socket, until
// ctx ends or reading fails. It always returns a non-nil error, which wraps
// ctx.Err() after ctx ended. It closes pc and returns after the handler calls it
// started have returned.
//
// [Query.Local] is the local address of pc, so a socket bound to an unspecified
// address gives the handler no arrival address; on a host with several
// addresses, such a socket may also answer from another address than the one
// asked. Bind one socket per address.
//
// A response over the size the client announced (512 bytes without EDNS, at
// most 1232) is sent without records and marked truncated.
func (s *Server) ServePacket(ctx context.Context, pc net.PacketConn) error {
	if s.handler == nil {
		return errors.Join(ErrNoHandler, pc.Close())
	}

	serveCtx, cancel := context.WithCancel(ctx)
	// Closing pc unblocks ReadFrom. A second Close only returns an error.
	stop := context.AfterFunc(ctx, func() { _ = pc.Close() })

	var wg sync.WaitGroup

	defer func() {
		cancel()
		wg.Wait()
		stop()

		_ = pc.Close()
	}()

	lim := s.newLimits()
	local := addrPort(pc.LocalAddr())
	buf := make([]byte, maxQuery+1)

	for {
		n, remote, err := pc.ReadFrom(buf)
		if ctx.Err() != nil {
			return fmt.Errorf("dns: serve packet: %w", ctx.Err())
		}

		if err != nil {
			return fmt.Errorf("dns: serve packet: %w", err)
		}

		s.dispatch(serveCtx, &wg, lim, exchange{
			msg:    append([]byte(nil), buf[:n]...),
			local:  local,
			remote: addrPort(remote),
			// A response that cannot be sent is lost, as any datagram may be.
			send: func(b []byte) { _, _ = pc.WriteTo(b, remote) },
		})
	}
}

// Serve answers the queries on the connections of l until ctx ends or accepting
// fails. It always returns a non-nil error, which wraps ctx.Err() after ctx
// ended. It closes l and its connections and returns after the handler calls it
// started have returned. When the process is out of file descriptors it waits
// and accepts again.
//
// A connection carries any number of queries, each preceded by its length in
// two bytes. Queries are handled at the same time and responses are written as
// they are ready, in any order. A connection with 32 queries still waiting for
// their response to be written is not read until one is. A message that would be
// dropped over UDP closes the connection. [Query.Local] and [Query.Remote] are
// the addresses of the connection.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	if s.handler == nil {
		return errors.Join(ErrNoHandler, l.Close())
	}

	serveCtx, cancel := context.WithCancel(ctx)
	// Closing l unblocks Accept. A second Close only returns an error.
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })

	var wg sync.WaitGroup

	defer func() {
		cancel()
		wg.Wait()
		stop()

		_ = l.Close()
	}()

	lim := s.newLimits()
	conns := make(chan struct{}, s.maxConns)

	for {
		c, err := l.Accept()
		if ctx.Err() != nil {
			if err == nil {
				_ = c.Close()
			}

			return fmt.Errorf("dns: serve: %w", ctx.Err())
		}

		if errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) {
			select {
			case <-ctx.Done():
			case <-time.After(acceptPause):
			}

			continue
		}

		if err != nil {
			return fmt.Errorf("dns: serve: %w", err)
		}

		select {
		case conns <- struct{}{}:
		default:
			q := Query{Local: addrPort(c.LocalAddr()), Remote: addrPort(c.RemoteAddr())}
			_ = c.Close()

			s.observe(Event{Query: q, Outcome: OutcomeLimited})

			continue
		}

		wg.Go(func() {
			defer func() { <-conns }()

			s.serveConn(serveCtx, c, lim)
		})
	}
}

func (s *Server) serveConn(ctx context.Context, c net.Conn, lim *limits) {
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })

	var wg sync.WaitGroup

	// A channel and not a mutex, so that tests with fake time see the writers
	// that wait as blocked.
	writing := make(chan struct{}, 1)

	// Queries already read are answered before the connection is closed.
	defer func() {
		wg.Wait()
		stop()

		_ = c.Close()
	}()

	send := func(msg []byte) {
		frame := binary.BigEndian.AppendUint16(make([]byte, 0, 2+len(msg)), uint16(len(msg)))
		frame = append(frame, msg...)

		writing <- struct{}{}

		defer func() { <-writing }()

		err := c.SetWriteDeadline(time.Now().Add(s.writeWait))
		if err == nil {
			_, err = c.Write(frame)
		}

		if err != nil {
			// The stream may hold half a response: it cannot be used again.
			_ = c.Close()
		}
	}

	local, remote := addrPort(c.LocalAddr()), addrPort(c.RemoteAddr())

	var length [2]byte

	// A place is taken for each message and given back when its response has
	// been written, or when it gets none.
	pending := make(chan struct{}, maxPending)

	for {
		pending <- struct{}{}

		if err := c.SetReadDeadline(time.Now().Add(s.idle)); err != nil {
			return
		}

		if _, err := io.ReadFull(c, length[:]); err != nil {
			return
		}

		n := int(binary.BigEndian.Uint16(length[:]))
		if n < headerLen || n > maxQuery {
			s.observe(Event{Query: Query{Local: local, Remote: remote}, Outcome: OutcomeInvalid})

			return
		}

		msg := make([]byte, n)
		if _, err := io.ReadFull(c, msg); err != nil {
			return
		}

		ok := s.dispatch(ctx, &wg, lim, exchange{
			msg: msg, local: local, remote: remote, limit: maxTCP, send: send,
			finished: func() { <-pending },
		})
		if !ok {
			return
		}
	}
}

// exchange is one message and the way back.
type exchange struct {
	msg    []byte
	local  netip.AddrPort
	remote netip.AddrPort
	// limit is the largest response of a stream; 0 for a datagram, whose limit
	// the request announces.
	limit int
	send  func([]byte)
	// finished, if not nil, is called once when nothing more is done with the
	// message.
	finished func()
}

func (x exchange) finish() {
	if x.finished != nil {
		x.finished()
	}
}

// dispatch refuses a message itself or starts a goroutine that asks the handler.
// It reports false if nothing more should be read: the message is not one that
// gets a response, or a stream stayed over the rate limit.
func (s *Server) dispatch(ctx context.Context, wg *sync.WaitGroup, lim *limits, x exchange) bool {
	asking := false

	defer func() {
		if !asking {
			x.finish()
		}
	}()

	req, ok := parseRequest(x.msg)
	q := Query{Name: req.name, Local: x.local, Remote: x.remote}

	if req.question != nil {
		q.Type = uint16(req.question.Type)
	}

	if !ok {
		s.observe(Event{Query: q, Outcome: OutcomeInvalid})

		return false
	}

	stream := x.limit != 0
	if !stream {
		x.limit = req.size
	}

	if !s.admit(ctx, lim, stream) {
		// A query still waiting when serving ends was not turned away by the
		// limit.
		if !stream || ctx.Err() == nil {
			s.observe(Event{Query: q, Outcome: OutcomeLimited})
		}

		return !stream
	}

	switch {
	case req.rcode != dnsmessage.RCodeSuccess:
		s.reply(&req, x, q, req.rcode, req.refusal)
	case lim.acquire():
		asking = true

		wg.Go(func() {
			defer x.finish()

			release := lim.release

			// A datagram keeps its place until its response is written and
			// observed: nothing else bounds the goroutines if either stalls.
			// A stream is bounded by maxPending.
			if !stream {
				defer lim.release()

				release = func() {}
			}

			s.resolve(ctx, &req, x, q, release)
		})
	case stream:
		s.reply(&req, x, q, dnsmessage.RCodeRefused, OutcomeLimited)
	default:
		s.observe(Event{Query: q, Outcome: OutcomeLimited})
	}

	return true
}

// admit takes a token of the rate limit. A stream waits for one, for up to the
// idle timeout, and so is not read meanwhile; a datagram does not wait.
func (s *Server) admit(ctx context.Context, lim *limits, stream bool) bool {
	end := time.Now().Add(s.idle)

	for {
		wait, ok := lim.take()
		if ok {
			return true
		}

		left := time.Until(end)
		if !stream || left <= 0 {
			return false
		}

		select {
		case <-ctx.Done():
			return false
		case <-time.After(min(max(wait, time.Millisecond), left)):
		}
	}
}

// reply sends a response without records.
func (s *Server) reply(req *request, x exchange, q Query, rcode dnsmessage.RCode, outcome Outcome) {
	s.write(req, x, rcode, nil, 0, Event{Query: q, Outcome: outcome})
}

// write builds and sends a response, then reports e.
func (s *Server) write(req *request, x exchange, rcode dnsmessage.RCode, addrs []netip.Addr, ttl uint32, e Event) {
	msg, truncated, err := req.response(rcode, addrs, ttl, x.limit)
	if err != nil {
		e.Outcome, e.Err = OutcomeFailed, err
		msg, truncated, err = req.response(dnsmessage.RCodeServerFailure, nil, 0, x.limit)
	}

	e.Truncated = truncated

	if err == nil {
		x.send(msg)
	}

	s.observe(e)
}

// resolve asks the handler and sends what it says. The response is sent even if
// the handler panics or ends its goroutine. release is called as soon as the
// handler is done: for a stream it gives back the place in the concurrency
// limit, so that a client that does not read its responses does not hold it.
func (s *Server) resolve(ctx context.Context, req *request, x exchange, q Query, release func()) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	var (
		answer   Answer
		err      error
		returned bool
	)

	defer func() {
		if !returned {
			if v := recover(); v != nil {
				err = fmt.Errorf("%w: panic: %v", ErrHandlerFailed, v)
			} else {
				err = fmt.Errorf("%w: goroutine ended", ErrHandlerFailed)
			}
		}

		// An answer that comes too late is not given out.
		if err == nil && ctx.Err() != nil {
			err = fmt.Errorf("%w: %w", ErrHandlerFailed, ctx.Err())
		}

		release()
		s.deliver(req, x, q, answer, err)
	}()

	answer, err = s.handler.Resolve(ctx, q)
	returned = true
}

func (s *Server) deliver(req *request, x exchange, q Query, answer Answer, err error) {
	var addrs []netip.Addr

	if err == nil && answer.Kind > Addresses {
		err = fmt.Errorf("%w: unknown kind %d", ErrHandlerFailed, answer.Kind)
	}

	if err == nil && answer.Kind == Addresses {
		addrs, err = answer.records(req.question.Type)
	}

	e := Event{Query: q}
	rcode := dnsmessage.RCodeSuccess

	switch {
	case err != nil:
		e.Outcome, e.Err = OutcomeFailed, err
		rcode = dnsmessage.RCodeServerFailure
	case answer.Kind == NameError:
		e.Outcome = OutcomeNameError
		rcode = dnsmessage.RCodeNameError
	case len(addrs) == 0:
		e.Outcome = OutcomeNoData
	default:
		e.Outcome = OutcomeAnswered
	}

	s.write(req, x, rcode, addrs, answer.ttlSeconds(), e)
}

func (s *Server) observe(e Event) {
	if s.observer == nil {
		return
	}

	defer func() { _ = recover() }()

	s.observer(e)
}

// addrPort returns the address and port of a, or the zero value if a does not
// have them. IPv4-mapped addresses are given as IPv4.
func addrPort(a net.Addr) netip.AddrPort {
	if a == nil {
		return netip.AddrPort{}
	}

	var ap netip.AddrPort

	if v, ok := a.(interface{ AddrPort() netip.AddrPort }); ok {
		ap = v.AddrPort()
	} else {
		ap, _ = netip.ParseAddrPort(a.String())
	}

	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}
