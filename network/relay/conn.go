package relay

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// refuseTimeout bounds sending the reply that refuses a stream.
const refuseTimeout = time.Second

// Conn is an accepted stream.
//
// The relay is told that its stream was accepted with the first Read, Write or
// CloseWrite, and sends nothing of the workload before. Closing a Conn before
// any of them refuses the stream, so a caller that does not accept the token
// closes it without reading.
//
// Read returns io.EOF when the workload has finished sending. A stream that was
// cut instead gives another error, such as io.ErrUnexpectedEOF.
//
// LocalAddr is the address and port the workload connected to, as the relay saw
// it. The relay vouches for it: it is not checked here and is as trustworthy as
// the holder of the token. RemoteAddr is the relay, not the workload.
type Conn struct{ net.Conn }

// session is what a Conn carries apart from the TLS connection.
type session struct {
	*tls.Conn

	raw     *watchedConn
	service Service
	local   netip.AddrPort
	// token is a function, so that printing a Conn does not print the token.
	token func() string

	once    sync.Once
	decided atomic.Bool
	err     error
}

func (c *Conn) session() *session {
	s, _ := c.Conn.(*session)
	return s
}

// Token returns the token the relay sent with the stream.
func (c *Conn) Token() string {
	if s := c.session(); s != nil {
		return s.token()
	}
	return ""
}

// Service returns what the stream carries.
func (c *Conn) Service() Service {
	if s := c.session(); s != nil {
		return s.service
	}
	return 0
}

// Abort ends the stream as a failure: the relay resets the workload's
// connection, which therefore does not take what it got for a complete answer.
// Use it when what feeds the stream broke; [Conn.Close] gives the workload a
// clean end. Before the stream is accepted it refuses it. After CloseWrite the
// workload has already seen the end.
func (c *Conn) Abort() error {
	if s := c.session(); s != nil {
		return s.abort()
	}
	return net.ErrClosed
}

// CloseWrite ends the sending direction. The workload sees the end of its input
// and can go on sending.
func (c *Conn) CloseWrite() error {
	if s := c.session(); s != nil {
		return s.CloseWrite()
	}
	return net.ErrClosed
}

func (s *session) answer(reply byte) error {
	s.once.Do(func() {
		s.decided.Store(true)
		if _, err := s.Conn.Write([]byte{reply}); err != nil {
			s.err = fmt.Errorf("relay: send reply: %w", err)
		}
	})
	return s.err
}

// Read accepts the stream if that has not happened and reads from it.
func (s *session) Read(b []byte) (int, error) {
	if err := s.answer(replyAccepted); err != nil {
		return 0, err
	}
	n, err := s.Conn.Read(b)
	return n, s.raw.end(err)
}

// Write accepts the stream if that has not happened and writes to it.
func (s *session) Write(b []byte) (int, error) {
	if err := s.answer(replyAccepted); err != nil {
		return 0, err
	}
	return s.Conn.Write(b) //nolint:wrapcheck // net.Conn callers inspect net.Error
}

// CloseWrite accepts the stream if that has not happened and half-closes it.
func (s *session) CloseWrite() error {
	if err := s.answer(replyAccepted); err != nil {
		return err
	}
	if err := s.Conn.CloseWrite(); err != nil {
		return fmt.Errorf("relay: close write: %w", err)
	}
	return nil
}

// abort cuts the connection without close_notify. Nothing is sent on an
// undecided stream either, so the relay takes it for a failure.
func (s *session) abort() error {
	s.decided.Store(true)
	// Closed first, so that a reply being sent cannot hold this up.
	err := s.raw.Close()
	s.once.Do(func() { s.err = net.ErrClosed })
	if err != nil {
		return fmt.Errorf("relay: abort: %w", err)
	}
	return nil
}

// Close refuses the stream if it was not accepted yet, and closes it.
func (s *session) Close() error {
	if !s.decided.Load() {
		_ = s.SetWriteDeadline(time.Now().Add(refuseTimeout))
		_ = s.answer(replyRefused)
	}
	return s.Conn.Close() //nolint:wrapcheck // net.Conn callers inspect net.ErrClosed
}

// LocalAddr returns the address the workload connected to.
func (s *session) LocalAddr() net.Addr { return net.TCPAddrFromAddrPort(s.local) }
