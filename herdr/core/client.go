package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

const (
	// Generation is the protocol generation this package speaks. It is
	// sent in hello; a core of another generation refuses the connection
	// with KindUnsupportedGeneration. A new generation means a new major
	// version of this module.
	Generation = 1

	// SchemaVersion is the herdr-core release whose API schema the types
	// in this package were checked against.
	SchemaVersion = "0.1.23"
)

// maxHelloLine bounds the plain-mode hello reply.
const maxHelloLine = 4 << 20

// Client is a framed connection to one herdr-core. Create it with Dial,
// DialSocket, DialCommand or NewClient.
//
// A Client is safe for concurrent use: calls run side by side on the one
// connection, and the core answers them in any order. It owns a reader
// goroutine, stopped by Close or by the connection ending. There is no
// automatic reconnect: when Done is closed, dial again and take a fresh
// snapshot (event sequence numbers restart with each core process).
type Client struct {
	conn   io.ReadWriteCloser
	r      *bufio.Reader
	log    *slog.Logger
	caller string

	hello    HelloResult
	methods  map[string]bool
	features map[string]bool

	nextID atomic.Int64

	// writeq holds frames waiting for the writer goroutine, under mu.
	writeq []*writeReq
	wake   chan struct{}

	mu      sync.Mutex
	pending map[int64]*pendingCall
	chans   map[uint32]*channel
	err     error
	closed  bool

	bg        sync.WaitGroup
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// writeReq is one frame queued for the writer goroutine. state is 0 while
// queued, 1 once the writer took it and 2 when its sender gave up first
// (the writer then skips it). done receives the write's outcome.
type writeReq struct {
	b     []byte
	state atomic.Int32
	done  chan error
}

type pendingCall struct {
	method    string
	opens     bool
	abandoned bool
	reply     chan reply
}

type reply struct {
	result json.RawMessage
	err    error
	ch     *channel
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		Kind string `json:"kind"`
		Hint string `json:"hint"`
	} `json:"data"`
}

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

func (e *rpcError) toError(method string) *Error {
	return &Error{Method: method, Code: e.Code, Kind: ErrorKind(e.Data.Kind), Message: e.Message, Hint: e.Data.Hint}
}

// NewClient speaks to a core over conn: it sends hello with framed mode
// and this package's Generation, then starts the reader goroutine. conn is
// any byte stream to a core, such as a Unix socket or the stdio of
// "hc connect". The Client owns conn from then on; on error NewClient
// closes it.
//
// It returns a *Error when the core refuses the hello (for example
// KindUnsupportedGeneration), an error wrapping ErrProtocol when the
// reply is malformed or the core did not switch to framed mode, or the
// context's error, wrapped. Options: WithLogger, WithCaller.
func NewClient(ctx context.Context, conn io.ReadWriteCloser, opts ...Option) (*Client, error) {
	o := newOptions(opts)
	c := &Client{
		conn:    conn,
		r:       bufio.NewReaderSize(conn, 64<<10),
		log:     o.logger,
		caller:  o.caller,
		pending: make(map[int64]*pendingCall),
		chans:   make(map[uint32]*channel),
		done:    make(chan struct{}),
		wake:    make(chan struct{}, 1),
	}
	if err := c.handshake(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	go c.readLoop()
	c.bg.Go(c.writeLoop)
	return c, nil
}

func (c *Client) handshake(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("core: hello: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.conn.Close() })
	err := c.hello1()
	if !stop() {
		return fmt.Errorf("core: hello: %w", ctx.Err())
	}
	return err
}

func (c *Client) hello1() error {
	req, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0", ID: 0, Method: "hello",
		Params: helloParams{Framed: true, Generation: Generation},
	})
	if err != nil {
		return fmt.Errorf("core: hello: %w", err)
	}
	if _, err := c.conn.Write(append(req, '\n')); err != nil {
		return fmt.Errorf("core: hello: %w: %w", ErrConnectionLost, err)
	}
	line, err := c.readLine()
	if err != nil {
		return err
	}
	var msg rpcMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		return fmt.Errorf("core: hello: %w: reply is not JSON: %w", ErrProtocol, err)
	}
	if msg.Error != nil {
		return msg.Error.toError("hello")
	}
	var h HelloResult
	if err := json.Unmarshal(msg.Result, &h); err != nil {
		return fmt.Errorf("core: hello: %w: %w", ErrProtocol, err)
	}
	if !h.Framed {
		return fmt.Errorf("core: hello: %w: the core did not switch to framed mode", ErrProtocol)
	}
	if h.Generation != Generation {
		return fmt.Errorf("core: hello: %w: generation %d, want %d", ErrProtocol, h.Generation, Generation)
	}
	c.hello = h
	c.methods = make(map[string]bool, len(h.Methods))
	for _, m := range h.Methods {
		c.methods[m] = true
	}
	c.features = make(map[string]bool, len(h.Features))
	for _, f := range h.Features {
		c.features[f] = true
	}
	return nil
}

func (c *Client) readLine() ([]byte, error) {
	var line []byte
	for {
		part, err := c.r.ReadSlice('\n')
		line = append(line, part...)
		if err == nil {
			return line, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, fmt.Errorf("core: hello: %w: %w", ErrConnectionLost, err)
		}
		if len(line) > maxHelloLine {
			return nil, fmt.Errorf("core: hello: %w: reply longer than %d bytes", ErrProtocol, maxHelloLine)
		}
	}
}

// Hello returns the core's answer to hello: its generation, version,
// identity, methods and features.
func (c *Client) Hello() HelloResult {
	h := c.hello
	h.Methods = slices.Clone(h.Methods)
	h.Features = slices.Clone(h.Features)
	return h
}

// Supports reports whether the core listed feature in hello, such as
// "attach", "size_control" or "put_chunks".
func (c *Client) Supports(feature string) bool { return c.features[feature] }

// HasMethod reports whether the core listed method in hello, such as
// "terminal.run".
func (c *Client) HasMethod(name string) bool { return c.methods[name] }

// Done returns a channel that is closed once the connection has ended,
// through Close or a failure. Err then says why.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err returns nil while the connection is open. After it ends, it returns
// ErrClosed if Close ended it, or an error wrapping ErrConnectionLost and
// the cause.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close ends the connection. Pending calls fail with ErrClosed, and
// streams and subscriptions end with it. Close waits for the reader
// goroutine to stop and returns the error of closing the transport;
// later calls return nil.
func (c *Client) Close() error {
	first := false
	c.closeOnce.Do(func() {
		first = true
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		if err := c.conn.Close(); err != nil {
			c.closeErr = fmt.Errorf("core: close: %w", err)
		}
		<-c.done
		c.bg.Wait()
	})
	if !first {
		return nil
	}
	return c.closeErr
}

// errHangUp is the cause of ErrConnectionLost when the core closed the
// connection between frames.
var errHangUp = errors.New("the core closed the connection")

func (c *Client) readLoop() {
	for {
		f, err := wire.Read(c.r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				// Not io.EOF itself: callers read that as a stream's clean end.
				err = errHangUp
			}
			c.fail(err)
			return
		}
		if f.Channel == 0 {
			if f.Kind == wire.Data {
				c.dispatch(f.Payload)
			}
			continue
		}
		c.mu.Lock()
		ch := c.chans[f.Channel]
		c.mu.Unlock()
		if ch == nil {
			c.log.Debug("core: frame for unknown channel", "channel", f.Channel, "kind", f.Kind)
			continue
		}
		if err := ch.push(f); err != nil {
			c.log.Debug("core: stream overran its credit", "channel", f.Channel)
		}
	}
}

// fail ends the connection after the reader stopped.
func (c *Client) fail(cause error) {
	c.mu.Lock()
	if c.closed {
		c.err = ErrClosed
	} else {
		c.err = fmt.Errorf("%w: %w", ErrConnectionLost, cause)
	}
	err := c.err
	pending := c.pending
	c.pending = map[int64]*pendingCall{}
	chans := c.chans
	c.chans = map[uint32]*channel{}
	c.mu.Unlock()
	_ = c.conn.Close()
	for _, p := range pending {
		p.reply <- reply{err: err}
	}
	for _, ch := range chans {
		ch.end(nil, err)
	}
	close(c.done)
}

func (c *Client) dispatch(payload []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(payload, &msg); err != nil {
		c.log.Debug("core: unreadable message", "error", err)
		return
	}
	if msg.Method != "" {
		c.log.Debug("core: ignoring a request from the core", "method", msg.Method)
		return
	}
	id, err := strconv.ParseInt(string(bytes.TrimSpace(msg.ID)), 10, 64)
	if err != nil {
		c.log.Debug("core: reply with an unknown id", "id", string(msg.ID))
		return
	}
	c.mu.Lock()
	p := c.pending[id]
	delete(c.pending, id)
	var ch *channel
	if p != nil && p.opens && msg.Error == nil {
		var r struct {
			Channel *uint32 `json:"channel"`
		}
		if json.Unmarshal(msg.Result, &r) == nil && r.Channel != nil && *r.Channel != 0 {
			ch = newChannel(c, *r.Channel)
			c.chans[*r.Channel] = ch
		}
	}
	// The reply is handed over under the lock, so abandon sees either a
	// pending call or a buffered reply, never neither.
	switch {
	case p == nil:
	case p.abandoned:
	case msg.Error != nil:
		p.reply <- reply{err: msg.Error.toError(p.method)}
	default:
		p.reply <- reply{result: msg.Result, ch: ch}
	}
	c.mu.Unlock()
	switch {
	case p == nil:
		c.log.Debug("core: reply for no pending call", "id", id)
	case p.abandoned && ch != nil:
		ch.closeLocal()
	}
}

// enqueue queues one frame for the writer goroutine. It fails when the
// connection has ended or the frame cannot be encoded.
func (c *Client) enqueue(channel uint32, kind byte, payload []byte) (*writeReq, error) {
	b, err := wire.Append(nil, channel, kind, payload)
	if err != nil {
		return nil, fmt.Errorf("%w: frame does not fit the wire format: %w", ErrInvalid, err)
	}
	req := &writeReq{b: b, done: make(chan error, 1)}
	c.mu.Lock()
	switch {
	case c.err != nil:
		err = c.err
	case c.closed:
		err = ErrClosed
	default:
		c.writeq = append(c.writeq, req)
	}
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return req, nil
}

// writeLoop is the only goroutine that writes to the connection, so a
// write blocked on a core that stopped reading holds up no caller: calls
// wait for it with their context. It ends with the connection.
func (c *Client) writeLoop() {
	for {
		select {
		case <-c.wake:
		case <-c.done:
			c.mu.Lock()
			q := c.writeq
			c.writeq = nil
			err := c.err
			c.mu.Unlock()
			for _, req := range q {
				req.done <- err
			}
			return
		}
		for {
			c.mu.Lock()
			var req *writeReq
			if len(c.writeq) > 0 {
				req = c.writeq[0]
				c.writeq[0] = nil
				c.writeq = c.writeq[1:]
			}
			c.mu.Unlock()
			if req == nil {
				break
			}
			if !req.state.CompareAndSwap(0, 1) {
				continue
			}
			if _, err := c.conn.Write(req.b); err != nil {
				_ = c.conn.Close()
				c.mu.Lock()
				cerr, closed := c.err, c.closed
				c.mu.Unlock()
				switch {
				case cerr != nil:
					err = cerr
				case closed:
					err = ErrClosed
				default:
					err = fmt.Errorf("%w: %w", ErrConnectionLost, err)
				}
				req.done <- err
				continue
			}
			req.done <- nil
		}
	}
}

// writeFrame writes one frame and waits for the write. A write blocks
// while the core is not reading; Close ends it.
func (c *Client) writeFrame(channel uint32, kind byte, payload []byte) error {
	req, err := c.enqueue(channel, kind, payload)
	if err != nil {
		return err
	}
	return <-req.done
}

// goWrite queues a frame without waiting for it, for writes that must not
// hold up the caller (cancel requests, CLOSE for abandoned channels).
func (c *Client) goWrite(channel uint32, kind byte, payload []byte) {
	_, _ = c.enqueue(channel, kind, payload)
}

// Call sends method with params and decodes the result into result, a
// pointer, or discards it when result is nil. params is encoded with
// encoding/json; nil sends no params. Call is the escape hatch for methods
// this package has no typed wrapper for; it does not check that the core
// offers the method.
//
// If ctx ends first, Call sends $/cancelRequest for the call and returns
// the context's error, wrapped. What the core then does depends on the
// method: waits, exec, put and login are aborted, send and run with wait
// are canceled cooperatively, anything else runs to completion. Errors
// are a *Error from the core, ErrClosed, ErrConnectionLost or an error
// wrapping ErrProtocol when the result does not decode.
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	_, err := c.call(ctx, method, params, result, false)
	return err
}

func (c *Client) call(ctx context.Context, method string, params, result any, opens bool) (*channel, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("core: %s: %w", method, err)
	}
	id := c.nextID.Add(1)
	body, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		return nil, fmt.Errorf("core: %s: %w", method, err)
	}
	p := &pendingCall{method: method, opens: opens, reply: make(chan reply, 1)}
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return nil, fmt.Errorf("core: %s: %w", method, err)
	}
	c.pending[id] = p
	c.mu.Unlock()
	req, err := c.enqueue(0, wire.Data, body)
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("core: %s: %w", method, err)
	}
	// First wait for the write's outcome, then for the reply; a reply may
	// also arrive before the writer reports.
	var r reply
	select {
	case werr := <-req.done:
		if werr != nil {
			c.mu.Lock()
			delete(c.pending, id)
			c.mu.Unlock()
			return nil, fmt.Errorf("core: %s: %w", method, werr)
		}
		select {
		case r = <-p.reply:
		case <-ctx.Done():
			c.abandon(id, p)
			return nil, fmt.Errorf("core: %s: %w", method, ctx.Err())
		}
	case r = <-p.reply:
	case <-ctx.Done():
		if req.state.CompareAndSwap(0, 2) {
			// Never written: nothing to cancel, and the frame leaves the
			// queue so a stalled core cannot make it grow.
			c.mu.Lock()
			delete(c.pending, id)
			if i := slices.Index(c.writeq, req); i >= 0 {
				c.writeq = slices.Delete(c.writeq, i, i+1)
			}
			c.mu.Unlock()
		} else {
			c.abandon(id, p)
		}
		return nil, fmt.Errorf("core: %s: %w", method, ctx.Err())
	}
	return c.finish(method, r, result)
}

// finish turns a call's reply into its outcome.
func (c *Client) finish(method string, r reply, result any) (*channel, error) {
	if r.err != nil {
		if e, ok := errors.AsType[*Error](r.err); ok {
			return nil, e
		}
		return nil, fmt.Errorf("core: %s: %w", method, r.err)
	}
	if result != nil {
		if err := json.Unmarshal(r.result, result); err != nil {
			if r.ch != nil {
				r.ch.closeLocal()
			}
			return nil, fmt.Errorf("core: %s: %w: %w", method, ErrProtocol, err)
		}
	}
	return r.ch, nil
}

// abandon gives up a call whose context ended: the core is asked to
// cancel it, and a stream channel its late reply opens is closed.
func (c *Client) abandon(id int64, p *pendingCall) {
	c.mu.Lock()
	_, waiting := c.pending[id]
	if waiting {
		if p.opens {
			p.abandoned = true
		} else {
			delete(c.pending, id)
		}
	}
	c.mu.Unlock()
	if !waiting {
		select {
		case r := <-p.reply:
			if r.ch != nil {
				r.ch.closeLocal()
			}
		default:
		}
		return
	}
	cancel, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": "$/cancelRequest", "params": map[string]int64{"id": id},
	})
	if err == nil {
		c.goWrite(0, wire.Data, cancel)
	}
}

// need reports ErrUnsupported when the core did not offer method.
func (c *Client) need(method string) error {
	if !c.methods[method] {
		return fmt.Errorf("core: %s: %w", method, ErrUnsupported)
	}
	return nil
}

// do is a typed call: it checks the method is offered, then calls it.
func (c *Client) do(ctx context.Context, method string, params, result any) error {
	if err := c.need(method); err != nil {
		return err
	}
	return c.Call(ctx, method, params, result)
}
