package natsoutbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/redact"
)

var (
	// ErrNotConnected is returned by [Switch.Publish] when there is no
	// connection that is up: nothing was applied yet, the switch is disabled
	// or closed, or the server is unreachable. It is temporary.
	ErrNotConnected = errors.New("natsoutbox: not connected")
	// ErrClosed is returned by [Switch.Apply] after [Switch.Close].
	ErrClosed = errors.New("natsoutbox: switch closed")
)

var errNoConnection = errors.New("the dial function returned no connection")

// Conn is one connection a [Switch] publishes through. A *[Publisher]
// satisfies it. Its methods must be safe for concurrent use.
type Conn interface {
	outbox.Publisher
	// Connected reports whether the destination is reachable now.
	Connected() bool
	// Close releases the connection. A Switch calls it once, after the
	// publishes it sent through the connection returned.
	Close()
}

// State is what a [Switch] is doing.
type State string

// The states of a [Switch].
const (
	// StateDisabled: nothing was applied yet, or [Switch.Disable] or
	// [Switch.Close] was called.
	StateDisabled State = "disabled"
	// StateConnecting: the first connection is being dialed, or the dial
	// returned a connection that has not been up yet.
	StateConnecting State = "connecting"
	// StateConnected: the connection is up.
	StateConnected State = "connected"
	// StateDisconnected: the connection was lost, or there is none because
	// every apply failed.
	StateDisconnected State = "disconnected"
)

// Status is the state of a [Switch] at one moment.
type Status struct {
	// State is what the switch is doing.
	State State
	// Since is when the switch first saw State. It notices that a connection
	// was lost or came back when Status or Publish looks, not when it
	// happens.
	Since time.Time
	// LastError is the latest failed apply, or temporary publish failure on
	// the current connection, since the last successful apply or disable.
	// Credentials and the user info of URLs are removed. Empty when there is
	// none.
	LastError string
	// LastErrorAt is when LastError happened; zero when it is empty.
	LastErrorAt time.Time
}

// SwitchOption configures a [Switch].
type SwitchOption func(*switchConfig)

type switchConfig struct {
	now      func() time.Time
	redactor *redact.Redactor
}

// WithClock sets the source of [Status.Since] and [Status.LastErrorAt]
// (default time.Now). A nil function is ignored.
func WithClock(now func() time.Time) SwitchOption {
	return func(c *switchConfig) {
		if now != nil {
			c.now = now
		}
	}
}

// WithRedactor sets what masks secrets in error text, for example one that
// the application registered its passwords with (default redact.New()). URL
// user info and NKey seeds are removed whatever it does. A nil redactor is
// ignored.
func WithRedactor(r *redact.Redactor) SwitchOption {
	return func(c *switchConfig) {
		if r != nil {
			c.redactor = r
		}
	}
}

// Switch is an outbox.Publisher that follows its settings: [Switch.Apply]
// replaces the connection while publishes go on, and [Switch.Status] tells
// how it is doing. S is whatever the dial function needs to connect. A new
// Switch is disabled.
//
// The zero Switch is not usable; make one with [NewSwitch]. A Switch is safe
// for concurrent use. No lock is held while it dials, publishes or closes a
// connection. Do not call Apply, Disable or Close from inside a publish (an
// ack hook, say): they wait for it to return.
//
// The outbox relay dead-letters a message after its attempt or age limit (by
// default 50 attempts or 24 hours), and [ErrNotConnected] counts as an
// attempt: do not run the relay while the switch is disabled. Dead messages
// can be requeued.
type Switch[S any] struct {
	dial func(context.Context, S) (Conn, error)
	cfg  switchConfig

	mu       sync.Mutex
	tail     <-chan struct{} // closed when the latest Apply has had its turn
	gen      uint64          // counts Disable and Close
	dialGen  uint64          // gen of the running dial
	dialing  bool
	enabled  bool
	closed   bool
	cur      *link
	retiring map[*link]struct{} // replaced, not closed yet
	state    State
	since    time.Time
	lastErr  string
	lastAt   time.Time
}

var _ outbox.Publisher = (*Switch[int])(nil)

// link is one connection and the publishes running on it. All fields but conn
// and done are guarded by Switch.mu.
type link struct {
	conn    Conn
	done    chan struct{} // closed once conn is closed
	users   int
	retired bool
	wasUp   bool
}

// NewSwitch returns a disabled switch that connects with dial. dial must
// return an error or a usable connection, give up when its context ends, and
// not tie the connection to that context. With [Connect]:
//
//	func(ctx context.Context, s Settings) (natsoutbox.Conn, error) {
//	    p, err := natsoutbox.Connect(ctx, s.URL, natsoutbox.WithCreds(s.Creds))
//	    if err != nil {
//	        return nil, err // not p: a nil *Publisher is not a nil Conn
//	    }
//	    return p, nil
//	}
//
// It returns an error wrapping [ErrInvalidOption] when dial is nil.
func NewSwitch[S any](dial func(ctx context.Context, settings S) (Conn, error), opts ...SwitchOption) (*Switch[S], error) {
	if dial == nil {
		return nil, fmt.Errorf("%w: nil dial function", ErrInvalidOption)
	}
	c := switchConfig{now: time.Now}
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	if c.redactor == nil {
		c.redactor = redact.New()
	}
	tail := make(chan struct{})
	close(tail)
	return &Switch[S]{
		dial: dial, cfg: c, tail: tail, retiring: map[*link]struct{}{},
		state: StateDisabled, since: c.now(),
	}, nil
}

// Apply connects with settings and, if that works, publishes through the new
// connection from then on and closes the old one after its publishes
// returned. If it fails, the old connection stays, [Switch.Status] shows the
// error and Apply returns it. Call it after the settings are committed.
//
// Concurrent calls run one at a time in the order they were made, so the last
// one wins. A Disable made after a call also wins over it: the call then
// connects nothing and returns nil.
//
// Apply returns after the old connection is closed, so its credentials can be
// revoked then. If ctx ends while it waits for that, it returns nil, because
// the settings are in use, and the old connection closes on its own.
//
// It returns [ErrClosed] after Close, an error wrapping ctx's if ctx ends
// before its turn, and otherwise the error of the dial function, with secrets
// removed from its text. errors.Is and errors.As still reach the original,
// whose text may hold them.
func (s *Switch[S]) Apply(ctx context.Context, settings S) error {
	old, err := s.swap(ctx, settings)
	if old == nil {
		return err
	}
	select {
	case <-old.done:
	case <-ctx.Done():
	}
	return nil
}

// swap is one turn of Apply: it dials and installs the connection, and
// returns the retired one.
func (s *Switch[S]) swap(ctx context.Context, settings S) (*link, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrClosed
	}
	gen, prev := s.gen, s.tail
	turn := make(chan struct{})
	s.tail = turn
	s.mu.Unlock()

	select {
	case <-prev:
	case <-ctx.Done():
		go func() { // keep the order of the calls behind this one
			<-prev
			close(turn)
		}()
		return nil, fmt.Errorf("natsoutbox: apply: %w", ctx.Err())
	}
	defer close(turn)

	s.mu.Lock()
	if s.gen != gen {
		defer s.mu.Unlock()
		return nil, s.superseded()
	}
	s.enabled, s.dialing, s.dialGen = true, true, gen
	s.observe(s.stateLocked(s.up()))
	s.mu.Unlock()

	conn, err := s.dial(ctx, settings)
	if err == nil && conn == nil {
		err = errNoConnection
	}
	up := err == nil && conn.Connected()

	s.mu.Lock()
	s.dialing = false
	if s.gen != gen {
		err := s.superseded()
		s.mu.Unlock()
		if conn != nil {
			conn.Close()
		}
		return nil, err
	}
	if err != nil {
		msg := s.record(err)
		s.observe(s.stateLocked(s.up()))
		s.mu.Unlock()
		return nil, &redactedError{msg: "natsoutbox: apply: " + msg, err: err}
	}
	old := s.cur
	s.cur = &link{conn: conn, done: make(chan struct{}), wasUp: up}
	s.lastErr, s.lastAt = "", time.Time{}
	s.observe(s.stateLocked(up))
	idle := s.retire(old)
	s.mu.Unlock()
	if idle {
		s.finish(old)
	}
	return old, nil
}

// superseded is what an Apply overtaken by Disable or Close returns.
func (s *Switch[S]) superseded() error {
	if s.closed {
		return ErrClosed
	}
	return nil
}

// Disable drops the connection: later publishes return [ErrNotConnected]
// until the next Apply. It returns after the publishes that were running
// returned and their connections are closed. Apply calls made before it
// connect nothing; a dial that is still running closes its connection when it
// returns.
func (s *Switch[S]) Disable() { s.shutdown(false) }

// Close disables the switch for good: Apply returns [ErrClosed] afterwards.
// It waits as [Switch.Disable] does and may be called more than once.
func (s *Switch[S]) Close() { s.shutdown(true) }

func (s *Switch[S]) shutdown(forGood bool) {
	s.mu.Lock()
	s.gen++
	s.closed = s.closed || forGood
	s.enabled = false
	old := s.cur
	s.cur = nil
	s.lastErr, s.lastAt = "", time.Time{}
	s.observe(StateDisabled)
	idle := s.retire(old)
	waiting := slices.Collect(maps.Keys(s.retiring))
	s.mu.Unlock()
	if idle {
		s.finish(old)
	}
	for _, l := range waiting {
		<-l.done
	}
}

// retire marks a replaced connection, if any, and reports whether it is idle,
// so the caller must finish it. s.mu is held.
func (s *Switch[S]) retire(l *link) bool {
	if l == nil {
		return false
	}
	l.retired = true
	s.retiring[l] = struct{}{}
	return l.users == 0
}

// finish closes a retired, idle connection. It is called once per link.
func (s *Switch[S]) finish(l *link) {
	l.conn.Close()
	s.mu.Lock()
	delete(s.retiring, l)
	s.mu.Unlock()
	close(l.done)
}

// Publish sends m through the current connection. It returns
// [ErrNotConnected] without sending when there is none or it is down, and
// otherwise returns the connection's error, wrapped.
func (s *Switch[S]) Publish(ctx context.Context, m outbox.Message) error {
	s.mu.Lock()
	l := s.cur
	if l == nil {
		s.mu.Unlock()
		return ErrNotConnected
	}
	l.users++
	s.mu.Unlock()
	defer s.release(l)

	up := l.conn.Connected()
	s.mu.Lock()
	if s.cur == l {
		l.wasUp = l.wasUp || up
		s.observe(s.stateLocked(up))
	}
	s.mu.Unlock()
	if !up {
		return ErrNotConnected
	}

	err := l.conn.Publish(ctx, m)
	if err != nil && ctx.Err() == nil && !IsPermanent(err) {
		s.mu.Lock()
		if s.cur == l {
			s.record(err)
		}
		s.mu.Unlock()
	}
	if err != nil {
		return fmt.Errorf("natsoutbox: switch: %w", err)
	}
	return nil
}

func (s *Switch[S]) release(l *link) {
	s.mu.Lock()
	l.users--
	idle := l.retired && l.users == 0
	s.mu.Unlock()
	if idle {
		s.finish(l)
	}
}

// Status returns the state of the switch now.
func (s *Switch[S]) Status() Status {
	for {
		s.mu.Lock()
		l := s.cur
		s.mu.Unlock()
		up := l != nil && l.conn.Connected()

		s.mu.Lock()
		if s.cur != l { // swapped meanwhile
			s.mu.Unlock()
			continue
		}
		if up {
			l.wasUp = true
		}
		s.observe(s.stateLocked(up))
		st := Status{State: s.state, Since: s.since, LastError: s.lastErr, LastErrorAt: s.lastAt}
		s.mu.Unlock()
		return st
	}
}

// up is the last known state of the current connection, without asking it.
func (s *Switch[S]) up() bool { return s.cur != nil && s.state == StateConnected }

// stateLocked derives the state, given whether the current connection is up.
func (s *Switch[S]) stateLocked(up bool) State {
	switch {
	case !s.enabled:
		return StateDisabled
	case s.cur != nil && up:
		return StateConnected
	case s.cur != nil && s.cur.wasUp:
		return StateDisconnected
	case s.cur != nil || s.dialing && s.dialGen == s.gen:
		return StateConnecting
	default:
		return StateDisconnected
	}
}

func (s *Switch[S]) observe(state State) {
	if state != s.state {
		s.state, s.since = state, s.cfg.now()
	}
}

// record stores err as the last error and returns its redacted text.
func (s *Switch[S]) record(err error) string {
	msg := scrub(s.cfg.redactor, err.Error())
	s.lastErr, s.lastAt = msg, s.cfg.now()
	return msg
}

var (
	userInfo = regexp.MustCompile(`[^\s"'(=,/]+@`)
	nkeySeed = regexp.MustCompile(`\bS[ACNOUX][A-Z2-7]{50,}`)
)

// scrub removes secrets from error text. A URL's user info is everything from
// "://" to the last "@" of the line, so that a password with spaces, slashes
// or commas goes too; it may take more than that, never less.
func scrub(r *redact.Redactor, msg string) string {
	lines := strings.Split(r.Text(msg), "\n")
	for i, line := range lines {
		parts := strings.Split(line, "://")
		for j := 1; j < len(parts); j++ {
			parts[j] = parts[j][strings.LastIndex(parts[j], "@")+1:]
		}
		lines[i] = strings.Join(parts, "://")
	}
	out := userInfo.ReplaceAllString(strings.Join(lines, "\n"), "")
	return nkeySeed.ReplaceAllString(out, "[REDACTED]")
}

// redactedError is an error whose text was scrubbed.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Unwrap() error { return e.err }
