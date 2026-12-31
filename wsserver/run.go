package wsserver

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/httpserver"
)

// reader reads all the time, so that pongs and close frames are handled
// between calls to Read, and hands over one message at a time. Once the
// connection is ending it discards what arrives.
func (c *Conn) reader(ctx context.Context) {
	for {
		typ, data, err := c.ws.Read(ctx)
		if err != nil {
			c.readFailed(err)
			return
		}
		c.received.Add(1)
		m := outbound{typ: Binary, data: data}
		if typ == websocket.MessageText {
			m.typ = Text
		}
		if c.Err() != nil {
			continue
		}
		c.parked.Store(true)
		select {
		case c.inbound <- m:
		case <-c.done:
		}
		c.parked.Store(false)
	}
}

func (c *Conn) readFailed(err error) {
	var closeErr websocket.CloseError
	timedOut := errors.Is(err, context.DeadlineExceeded)
	switch {
	case errors.As(err, &closeErr):
		c.lost(StatusCode(closeErr.Code), closeErr.Reason)
	case errors.Is(err, websocket.ErrMessageTooBig):
		c.end(ErrMessageTooBig)
	case c.pingOutstanding.Load() && (timedOut || errors.Is(err, net.ErrClosed)):
		// The library limits the write of a ping and closes the connection
		// when that expires.
		c.end(ErrPingTimeout)
	case timedOut:
		c.end(ErrWriteTimeout)
	default:
		c.lost(statusAbnormal, "")
	}
}

// writer sends the queued messages and then the close frame.
func (c *Conn) writer(ctx context.Context) {
	for {
		m, pr, ok := c.queue.pop()
		if !ok {
			select {
			case <-c.queue.ready:
			case <-c.done:
				if c.queue.empty() {
					c.closeHandshake()
					return
				}
			}
			continue
		}
		typ := websocket.MessageBinary
		if m.typ == Text {
			typ = websocket.MessageText
		}
		c.writes.Add(1)
		err := c.ws.Write(ctx, typ, m.data)
		c.writes.Add(1)
		c.queue.release(pr, len(m.data))
		if err != nil {
			c.writeFailed(err)
			return
		}
	}
}

// writeFailed gives the reader, which may know why the connection broke, the
// first word.
func (c *Conn) writeFailed(err error) {
	if !c.parked.Load() {
		select {
		case <-c.done:
			return
		case <-c.clock.After(c.cfg.closeTimeout):
		}
	}
	if c.pingOutstanding.Load() && errors.Is(err, net.ErrClosed) {
		c.end(ErrPingTimeout)
		return
	}
	c.lost(statusAbnormal, "")
}

func (c *Conn) closeHandshake() {
	c.mu.Lock()
	mode, code, reason := c.mode, c.code, c.reason
	c.mu.Unlock()
	if mode != endCut {
		// The supervisor cuts the connection if this takes too long, and
		// there is nothing to do about a peer that answers badly.
		_ = c.ws.Close(websocket.StatusCode(code), reason)
	}
}

// supervisor owns the timers and the teardown of a connection.
type supervisor struct {
	c *Conn
	// drain, reqDone and signal are set to nil once seen or closed.
	drain   <-chan struct{}
	reqDone <-chan struct{}
	// reqCause returns why the request's context ended.
	reqCause func() error
	signal   <-chan struct{}
	guard    Guard

	// startPing and startCheck send their result to pingResult and
	// checkResult; they hold the contexts, which cancelPings and
	// cancelChecks end.
	startPing    func()
	startCheck   func() context.CancelFunc
	cancelPings  context.CancelFunc
	cancelChecks context.CancelFunc

	pingResult chan error
	pingNext   <-chan time.Time
	pongBy     <-chan time.Time
	pinging    bool
	// armedBusy and armedReceived describe the connection when the wait for
	// the pong was last armed: a write or a waiting reader, and the count
	// of messages.
	armedBusy     bool
	armedReceived uint64

	writeCheck <-chan time.Time
	lastWrite  uint64

	cancelOne    context.CancelFunc
	checkResult  chan error
	checkNext    <-chan time.Time
	checkBy      <-chan time.Time
	checking     bool
	checkPending bool
}

// run watches the connection until it ends and then takes it down. reqCtx is
// the request's context, base the one for the connection's own work.
func (s *supervisor) run(reqCtx, base context.Context, readerDone, writerDone <-chan struct{}) {
	c := s.c
	pingCtx, cancelPings := context.WithCancel(base)
	defer cancelPings()
	checkCtx, cancelChecks := context.WithCancel(base)
	defer cancelChecks()
	s.cancelPings, s.cancelChecks = cancelPings, cancelChecks
	s.startPing = func() {
		go func() { s.pingResult <- c.ws.Ping(pingCtx) }()
	}
	check := s.guard.Check
	s.startCheck = func() context.CancelFunc {
		ctx, cancel := context.WithCancel(checkCtx)
		go s.runCheck(ctx, check)
		return cancel
	}
	s.reqDone, s.reqCause = reqCtx.Done(), func() error { return context.Cause(reqCtx) }
	s.signal = s.guard.Signal
	s.pingNext = c.clock.After(c.cfg.pingEvery)
	s.writeCheck = c.clock.After(c.cfg.writeTimeout)
	if s.guard.Check != nil {
		s.checkNext = c.clock.After(s.guard.every())
	}

	for running := true; running; {
		select {
		case <-c.done:
			running = false
		case <-s.reqDone:
			s.requestEnded()
		case <-s.drain:
			s.drain = nil
			c.end(ErrDraining)
		case <-s.pingNext:
			s.pingNext = nil
			c.pingOutstanding.Store(true)
			s.armPong()
			s.ping()
		case err := <-s.pingResult:
			s.pinged(err)
		case <-s.pongBy:
			if s.excused() {
				s.armPong()
			} else {
				c.end(ErrPingTimeout)
			}
		case <-s.writeCheck:
			// The same write as one timeout ago is still running.
			seq := c.writes.Load()
			if seq%2 == 1 && seq == s.lastWrite {
				c.end(ErrWriteTimeout)
			}
			s.lastWrite = seq
			s.writeCheck = c.clock.After(c.cfg.writeTimeout)
		case _, ok := <-s.signal:
			s.signaled(ok)
		case <-s.checkNext:
			s.check()
		case cause := <-s.checkResult:
			s.checked(cause)
		case <-s.checkBy:
			s.checkExpired()
		}
	}
	s.teardown(readerDone, writerDone)
}

func (s *supervisor) requestEnded() {
	s.reqDone = nil
	switch cause := s.reqCause(); {
	case errors.Is(cause, httpserver.ErrDraining):
		s.c.end(ErrDraining)
	case s.guard.signedOut(cause):
		s.revoke(ErrSessionEnded)
	default:
		s.c.end(ErrClosed)
	}
}

// revoke ends the connection for what the guard found. A connection that is
// already flushing keeps its cause and loses what is still queued.
func (s *supervisor) revoke(cause error) {
	s.c.end(cause)
	s.c.queue.stop(true)
}

func (s *supervisor) signaled(open bool) {
	if !open {
		s.signal = nil
		return
	}
	s.check()
}

// runCheck runs one check and sends the cause of the end it asks for, nil for
// none. The default stands when the check panics or never returns.
func (s *supervisor) runCheck(ctx context.Context, check func(context.Context) error) {
	cause := ErrGuardFailed
	defer func() {
		if v := recover(); v != nil {
			s.c.logPanic("websocket session check panicked", v)
		}
		s.checkResult <- cause
	}()
	cause = classify(check(ctx))
}

func (s *supervisor) checkExpired() {
	s.checkBy = nil
	s.warnCheck()
	s.revoke(ErrGuardFailed)
}

func (s *supervisor) ping() {
	s.pinging = true
	s.startPing()
}

func (s *supervisor) pinged(err error) {
	s.pinging = false
	switch {
	case err == nil:
		s.c.pingOutstanding.Store(false)
		s.pongBy = nil
		s.pingNext = s.c.clock.After(s.c.cfg.pingEvery)
	case errors.Is(err, context.DeadlineExceeded):
		// The ping did not get its turn to write; the connection is open.
		s.ping()
	case s.c.parked.Load():
		// The library closed the connection and the reader, which waits
		// for the application, will not notice.
		s.c.end(ErrPingTimeout)
	}
}

func (s *supervisor) armPong() {
	s.armedBusy = s.c.writes.Load()%2 == 1 || s.c.parked.Load()
	s.armedReceived = s.c.received.Load()
	s.pongBy = s.c.clock.After(s.c.cfg.pingTimeout)
}

// excused reports whether a missing pong says nothing about the peer: the
// link or the application was busy.
func (s *supervisor) excused() bool {
	c := s.c
	return s.pinging && (s.armedBusy || c.writes.Load()%2 == 1 ||
		c.received.Load() != s.armedReceived || c.parked.Load())
}

// check runs the guard's check, or notes that another run is wanted.
func (s *supervisor) check() {
	if s.checking {
		s.checkPending = true
		return
	}
	s.checking, s.checkPending = true, false
	s.checkNext = nil
	s.checkBy = s.c.clock.After(checkTimeout)
	s.cancelOne = s.startCheck()
}

func (s *supervisor) checked(cause error) {
	s.checking, s.checkBy = false, nil
	s.cancelOne()
	if cause != nil {
		if errors.Is(cause, ErrGuardFailed) {
			s.warnCheck()
		}
		s.revoke(cause)
		return
	}
	if s.checkPending {
		s.check()
		return
	}
	s.checkNext = s.c.clock.After(s.guard.every())
}

func (s *supervisor) warnCheck() {
	s.c.logger.Warn("websocket session check failed", s.c.log...)
}

// flush waits for the writer, at most the close timeout. The sign-in can end
// while the queue is being sent, so the guard is still watched.
func (s *supervisor) flush(writerDone <-chan struct{}) {
	late := s.c.clock.After(s.c.cfg.closeTimeout)
	for {
		select {
		case <-writerDone:
			return
		case <-late:
			return
		case <-s.reqDone:
			s.requestEnded()
		case _, ok := <-s.signal:
			s.signaled(ok)
		case <-s.checkNext:
			s.check()
		case cause := <-s.checkResult:
			s.checked(cause)
		case <-s.checkBy:
			s.checkExpired()
		}
	}
}

// teardown lets the writer finish within the close timeout, closes the
// network connection and waits for every goroutine of the connection.
func (s *supervisor) teardown(readerDone, writerDone <-chan struct{}) {
	c := s.c
	c.mu.Lock()
	mode := c.mode
	c.mu.Unlock()
	switch mode {
	case endFlush:
		s.flush(writerDone)
		s.cancelChecks()
	case endDrop:
		s.cancelChecks()
		select {
		case <-writerDone:
		case <-c.clock.After(c.cfg.closeTimeout):
		}
	case endCut:
		s.cancelChecks()
	}
	// Closing fails only for a connection that is already closed.
	_ = c.raw.Close()
	close(c.closed)
	// Not before: the library closes the connection when the context of a
	// ping ends during its write.
	s.cancelPings()
	<-writerDone
	_ = c.ws.CloseNow()
	<-readerDone
	if s.pinging {
		<-s.pingResult //nolint:errcheck // the connection is over, so is the result's use
	}
	if s.checking {
		<-s.checkResult //nolint:errcheck // the connection is over, so is the result's use
		s.cancelOne()
	}
}
