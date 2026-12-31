package wsserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/clock"
)

// MessageType is the kind of a WebSocket message.
type MessageType int

// The message types.
const (
	// Text is a message that must be valid UTF-8; a browser fails the
	// connection otherwise.
	Text MessageType = iota + 1
	// Binary is a message of any bytes.
	Binary
)

// Priority orders queued messages.
type Priority int

// The priorities.
const (
	// Control passes queued bulk messages.
	Control Priority = iota
	// Bulk is for the data that makes up the volume.
	Bulk
)

// StatusCode is a WebSocket close code.
type StatusCode int

// Close codes that Conn.Close accepts, besides 3000 to 4999.
const (
	StatusNormal          StatusCode = 1000
	StatusGoingAway       StatusCode = 1001
	StatusPolicyViolation StatusCode = 1008
	StatusInternalError   StatusCode = 1011
)

const (
	statusTooBig StatusCode = 1009
	// maxReasonBytes is what fits in a close frame next to the code.
	maxReasonBytes = 123
)

func validClose(code StatusCode, reason string) bool {
	switch code {
	case StatusNormal, StatusGoingAway, StatusPolicyViolation, StatusInternalError:
	default:
		if code < 3000 || code > 4999 {
			return false
		}
	}
	return len(reason) <= maxReasonBytes && utf8.ValidString(reason)
}

// endMode says how a connection ends.
type endMode int

const (
	endFlush endMode = iota // send the queue, then the close frame
	endDrop                 // drop the queue, send the close frame
	endCut                  // drop the queue and cut the connection
)

// Conn is an accepted WebSocket. All methods are safe for concurrent use. It
// must not be copied.
type Conn struct {
	ws *websocket.Conn
	// raw is the network connection under any TLS layer, so that closing
	// it never blocks.
	raw    net.Conn
	cfg    connConfig
	clock  clock.Clock
	logger *slog.Logger
	// log names the connection in log records.
	log      []any
	protocol string
	queue    *sendQueue

	// inbound hands one message at a time from the reader to Read.
	inbound chan outbound
	// done is closed when the connection starts to end, closed when the
	// network connection is closed.
	done, closed chan struct{}

	// writes is odd while a data message is being written.
	writes   atomic.Uint64
	received atomic.Uint64
	// parked is true while the reader waits for the application.
	parked          atomic.Bool
	pingOutstanding atomic.Bool

	mu     sync.Mutex
	cause  error
	mode   endMode
	code   StatusCode
	reason string
	// cancels are the contexts made by Context that are still in use.
	cancels    map[uint64]context.CancelCauseFunc
	nextCancel uint64
}

// finish starts the end of the connection. The first call wins.
func (c *Conn) finish(cause error, mode endMode, code StatusCode, reason string) {
	c.mu.Lock()
	if c.cause != nil {
		c.mu.Unlock()
		return
	}
	c.cause, c.mode, c.code, c.reason = cause, mode, code, reason
	cancels := c.cancels
	c.cancels = nil
	c.mu.Unlock()

	c.queue.stop(mode != endFlush)
	for _, cancel := range cancels {
		cancel(cause)
	}
	close(c.done)
}

// end ends the connection for a cause the module found, with its default
// close status.
func (c *Conn) end(cause error) {
	var (
		mode   = endDrop
		code   StatusCode
		reason string
		custom bool
	)
	switch {
	case errors.Is(cause, ErrDraining):
		mode, code, custom = endFlush, StatusGoingAway, true
	case errors.Is(cause, ErrClosed):
		code, custom = StatusGoingAway, true
	case errors.Is(cause, ErrSessionEnded):
		code, reason, custom = StatusPolicyViolation, "session ended", true
	case errors.Is(cause, ErrGuardFailed):
		code, reason, custom = StatusInternalError, "check failed", true
	case errors.Is(cause, ErrMessageTooBig):
		code = statusTooBig
	default:
		mode = endCut
	}
	if c.Err() != nil {
		return
	}
	if custom && c.cfg.closeStatus != nil {
		if cc, cr, ok := c.askCloseStatus(cause); ok {
			if validClose(cc, cr) {
				code, reason = cc, cr
			} else {
				c.logger.Warn("websocket close status refused, using the default", slog.Int("code", int(cc)))
			}
		}
	}
	c.finish(cause, mode, code, reason)
}

// askCloseStatus calls the application's function. It runs on a goroutine of
// its own, so that a panic or runtime.Goexit in it, which both mean no choice,
// does not end the one that has to finish the connection.
func (c *Conn) askCloseStatus(cause error) (StatusCode, string, bool) {
	type answer struct {
		code   StatusCode
		reason string
		ok     bool
	}
	answered := make(chan answer, 1)
	go func() {
		var a answer
		defer func() {
			if v := recover(); v != nil {
				c.logPanic("websocket close status panicked", v)
			}
			answered <- a
		}()
		a.code, a.reason, a.ok = c.cfg.closeStatus(cause)
	}()
	a := <-answered
	return a.code, a.reason, a.ok
}

// logPanic logs a recovered panic of the application's code. The value may
// hold anything, so only its type is logged.
func (c *Conn) logPanic(msg string, v any) {
	c.logger.Error(msg, append(slices.Clip(c.log),
		slog.String("panic_type", fmt.Sprintf("%T", v)),
		slog.String("stack", string(debug.Stack())))...)
}

// lost ends the connection for a peer that closed or vanished.
func (c *Conn) lost(code StatusCode, reason string) {
	c.finish(&CloseError{Code: code, Reason: reason}, endCut, 0, "")
}

// Read returns the next message. Unlike the underlying library, a canceled
// ctx leaves the connection open. Once the connection has started to end it
// returns the cause (see Err) and no more messages, so input that arrives
// after a sign-out is never acted on. Concurrent calls each get different
// messages. It returns ctx's error wrapped when ctx ends first.
func (c *Conn) Read(ctx context.Context) (MessageType, []byte, error) {
	if err := c.Err(); err != nil {
		return 0, nil, err
	}
	if err := ctx.Err(); err != nil {
		return 0, nil, fmt.Errorf("wsserver: read: %w", err)
	}
	select {
	case m := <-c.inbound:
		if err := c.Err(); err != nil {
			return 0, nil, err
		}
		return m.typ, m.data, nil
	case <-c.done:
		return 0, nil, c.Err()
	case <-ctx.Done():
		return 0, nil, fmt.Errorf("wsserver: read: %w", ctx.Err())
	}
}

// Send copies p into the queue of its priority and returns; it waits while
// that queue is full. A nil error means queued, not delivered. It returns
// ctx's error wrapped, ErrMessageTooLarge for a message that could never
// fit, ErrInvalidOption for an unknown priority or type, or the cause once
// the connection has started to end.
func (c *Conn) Send(ctx context.Context, pr Priority, typ MessageType, p []byte) error {
	if err := c.sendable(pr, typ); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("wsserver: send: %w", err)
	}
	return c.sendError(c.queue.push(ctx, c.done, pr, typ, p))
}

// TrySend is Send that returns ErrQueueFull instead of waiting. It also
// returns ErrQueueFull while another sender of the same priority waits.
func (c *Conn) TrySend(pr Priority, typ MessageType, p []byte) error {
	if err := c.sendable(pr, typ); err != nil {
		return err
	}
	return c.sendError(c.queue.tryPush(pr, typ, p))
}

func (c *Conn) sendable(pr Priority, typ MessageType) error {
	if pr != Control && pr != Bulk {
		return fmt.Errorf("%w: unknown priority %d", ErrInvalidOption, pr)
	}
	if typ != Text && typ != Binary {
		return fmt.Errorf("%w: unknown message type %d", ErrInvalidOption, typ)
	}
	return c.Err()
}

func (c *Conn) sendError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errStopped):
		return c.Err()
	default:
		// The queue's own errors, and the context's, which it has wrapped.
		return err
	}
}

// Close sends what is queued, then the close frame, and waits until the
// connection is closed, at most the close timeout.
//
// The guard is still watched while it sends: a sign-out or a failed check
// drops what is left. That holds only while the handler stays, because its
// return ends the request's context and runs its deferred calls, such as the
// one that closes a session watch. A handler should therefore call Close
// before it returns, also on a connection that is draining.
//
// Codes other than 1000, 1001, 1008, 1011 and 3000 to 4999, and reasons over
// 123 bytes or not valid UTF-8, are refused with ErrInvalidOption and leave
// the connection open. On a connection that has already started to end it
// waits and returns nil. Safe to defer. It takes no context: the close timeout
// bounds it.
func (c *Conn) Close(code StatusCode, reason string) error {
	if !validClose(code, reason) {
		return fmt.Errorf("%w: close code %d with a reason of %d bytes", ErrInvalidOption, code, len(reason))
	}
	c.finish(ErrClosed, endFlush, code, reason)
	<-c.closed
	return nil
}

// Done is closed when the connection starts to end.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err returns why the connection ended, nil while it is open.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cause
}

// Context returns a copy of ctx that is also canceled, with Err as its cause,
// when the connection starts to end. Use it for what feeds the socket. Call
// the returned function when done.
func (c *Conn) Context(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cause != nil {
		cancel(c.cause)
		return ctx, func() {}
	}
	if c.cancels == nil {
		c.cancels = map[uint64]context.CancelCauseFunc{}
	}
	c.nextCancel++
	id := c.nextCancel
	c.cancels[id] = cancel
	return ctx, func() {
		c.mu.Lock()
		delete(c.cancels, id)
		c.mu.Unlock()
		cancel(context.Canceled)
	}
}

// Protocol returns the agreed application subprotocol.
func (c *Conn) Protocol() string { return c.protocol }
