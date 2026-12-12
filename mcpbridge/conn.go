package mcpbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP methods the bridge looks at.
const (
	methodInitialize      = "initialize"
	notificationCancelled = "notifications/cancelled" //nolint:misspell // the MCP method's name
)

// conn is the server side of one connection: an [mcp.Transport] and
// [mcp.Connection] whose Read returns what HandleMCP queued and whose
// Write routes the server's messages. Every method is safe for concurrent
// use.
type conn struct {
	s  *Session
	ss *mcp.ServerSession // set once connected

	initialized bool // an initialize request was passed on; under s.mu

	mu     sync.Mutex
	queue  []jsonrpc.Message // for Read
	wake   chan struct{}     // closed and replaced when the queue grows or eof is set
	eof    bool              // Read returns io.EOF
	closed bool              // Close ran; pending is nil
	// pending holds the requests the server has not answered, by ID: the
	// channel of the waiting HandleMCP, or nil once the request was
	// canceled, which keeps its ID in use until the response comes.
	pending map[jsonrpc.ID]chan *jsonrpc.Response
}

var (
	_ mcp.Transport  = (*conn)(nil)
	_ mcp.Connection = (*conn)(nil)
)

func newConn(s *Session) *conn {
	return &conn{s: s, wake: make(chan struct{}), pending: map[jsonrpc.ID]chan *jsonrpc.Response{}}
}

// Connect implements [mcp.Transport]: a conn is its own connection.
func (c *conn) Connect(context.Context) (mcp.Connection, error) { return c, nil }

// SessionID implements [mcp.Connection]: there is no transport session ID.
func (*conn) SessionID() string { return "" }

// wakeLocked wakes Read.
func (c *conn) wakeLocked() {
	close(c.wake)
	c.wake = make(chan struct{})
}

// push queues a message for the server; it is dropped once Read is done.
func (c *conn) push(m jsonrpc.Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.eof {
		return
	}
	c.queue = append(c.queue, m)
	c.wakeLocked()
}

// call passes a request to the server and waits for its response.
func (c *conn) call(ctx context.Context, req *jsonrpc.Request) (json.RawMessage, error) {
	ch := make(chan *jsonrpc.Response, 1)
	c.mu.Lock()
	switch {
	case c.eof:
		c.mu.Unlock()
		return nil, ErrClosed
	case c.inUseLocked(req.ID):
		c.mu.Unlock()
		return errorResponse(req.ID, jsonrpc.CodeInvalidRequest, fmt.Sprintf("mcpbridge: request ID %v is already in use", req.ID.Raw())), nil
	}
	c.pending[req.ID] = ch
	c.queue = append(c.queue, req)
	c.wakeLocked()
	c.mu.Unlock()

	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, ErrClosed
		}
		data, err := jsonrpc.EncodeMessage(resp)
		if err != nil {
			return nil, fmt.Errorf("mcpbridge: %s response: %w", req.Method, err)
		}
		return data, nil
	case <-ctx.Done():
		c.cancel(ctx, req.ID)
		return nil, fmt.Errorf("mcpbridge: %s: %w", req.Method, ctx.Err())
	}
}

// inUseLocked reports whether a request with this ID awaits its response.
func (c *conn) inUseLocked(id jsonrpc.ID) bool {
	_, ok := c.pending[id]
	return ok
}

// cancel stops waiting for the response to the request id and tells the
// server to cancel it.
func (c *conn) cancel(ctx context.Context, id jsonrpc.ID) {
	reason := "canceled"
	if err := context.Cause(ctx); err != nil {
		reason = err.Error()
	}
	params, _ := json.Marshal(&mcp.CancelledParams{RequestID: id.Raw(), Reason: reason})
	c.mu.Lock()
	defer c.mu.Unlock()
	if ch, ok := c.pending[id]; !ok || ch == nil {
		return // answered or closed meanwhile
	}
	c.pending[id] = nil
	if !c.eof {
		c.queue = append(c.queue, &jsonrpc.Request{Method: notificationCancelled, Params: params})
		c.wakeLocked()
	}
}

// Read implements [mcp.Connection]: the next queued message, or io.EOF
// once the connection is shutting down.
func (c *conn) Read(ctx context.Context) (jsonrpc.Message, error) {
	for {
		c.mu.Lock()
		if c.eof {
			c.mu.Unlock()
			return nil, io.EOF
		}
		if len(c.queue) > 0 {
			m := c.queue[0]
			c.queue[0] = nil
			c.queue = c.queue[1:]
			c.mu.Unlock()
			return m, nil
		}
		wake := c.wake
		c.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return nil, fmt.Errorf("mcpbridge: read: %w", ctx.Err())
		}
	}
}

// Write implements [mcp.Connection]. A response goes to the HandleMCP call
// waiting for it; a notification goes to the session's SendFunc; a request
// is answered at once with an error, because the client cannot answer it.
// Write never fails: a failed Write would break the connection.
func (c *conn) Write(ctx context.Context, msg jsonrpc.Message) error {
	log := c.s.bridge.log
	switch m := msg.(type) {
	case *jsonrpc.Response:
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch == nil {
			log.DebugContext(ctx, "mcpbridge: dropped the response to a canceled request", "id", m.ID.Raw())
			return nil
		}
		ch <- m
	case *jsonrpc.Request:
		if m.IsCall() {
			log.DebugContext(ctx, "mcpbridge: refused a server-to-client request", "method", m.Method, "id", m.ID.Raw())
			c.push(&jsonrpc.Response{ID: m.ID, Error: &jsonrpc.Error{
				Code:    jsonrpc.CodeMethodNotFound,
				Message: fmt.Sprintf("mcpbridge: %s: the in-process channel carries no requests from the server to the client", m.Method),
			}})
			return nil
		}
		if c.s.send == nil {
			log.DebugContext(ctx, "mcpbridge: dropped a notification", "method", m.Method)
			return nil
		}
		data, err := jsonrpc.EncodeMessage(m)
		if err == nil {
			err = c.s.send(ctx, data)
		}
		if err != nil {
			log.DebugContext(ctx, "mcpbridge: notification not delivered", "method", m.Method, "error", err)
		}
	}
	return nil
}

// Close implements [mcp.Connection]: Read returns io.EOF, and requests
// still waiting for a response get none.
func (c *conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	c.eof = true
	c.queue = nil
	c.wakeLocked()
	for _, ch := range c.pending {
		if ch != nil {
			close(ch)
		}
	}
	c.pending = nil
	return nil
}

// shutdown ends the connection: Read returns io.EOF, which cancels the
// server's running handlers, then the server session closes once they
// have returned.
func (c *conn) shutdown() error {
	c.mu.Lock()
	if !c.eof {
		c.eof = true
		c.queue = nil
		c.wakeLocked()
	}
	c.mu.Unlock()
	err := c.ss.Close()
	_ = c.Close()
	if err != nil {
		return fmt.Errorf("mcpbridge: close: %w", err)
	}
	return nil
}
