package mcpbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// Session is one MCP connection to a [Bridge]'s server: a client's
// initialize handshake and the state that follows it. Create one with
// [Bridge.NewSession] or [Bridge.NewMCPSession].
//
// An initialize request on a session that already had one starts the
// connection over, as a client that reconnects expects: the session
// connects afresh to the server and closes the previous connection, whose
// pending requests fail with [ErrClosed].
//
// HandleMCP and Close are safe for concurrent use.
type Session struct {
	bridge *Bridge
	send   SendFunc

	mu       sync.Mutex
	cur      *conn
	closed   bool
	retiring sync.WaitGroup // connections replaced by a new initialize

	closeOnce sync.Once
	closeErr  error
}

// newSession connects a session to b's server.
func newSession(ctx context.Context, b *Bridge, send SendFunc) (*Session, error) {
	s := &Session{bridge: b, send: send}
	c, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	s.cur = c
	return s, nil
}

// connect connects a new connection to the server; its handlers run with
// ctx's values.
func (s *Session) connect(ctx context.Context) (*conn, error) {
	c := newConn(s)
	ss, err := s.bridge.server.Connect(context.WithoutCancel(ctx), c, nil)
	if err != nil {
		return nil, fmt.Errorf("mcpbridge: connect: %w", err)
	}
	c.ss = ss
	return c, nil
}

// HandleMCP passes one JSON-RPC message from the client to the server and
// returns the server's response:
//
//   - A request: the response with the same ID, once the server has
//     answered. When ctx ends first, the server gets the MCP cancellation
//     notification for the request, which cancels its handler's context,
//     and HandleMCP returns ctx's error. The request's ID stays in use
//     until the server answers, and that late response is dropped.
//   - A notification: nil as soon as the server has it queued.
//   - A response: nil. The bridge sends the client no requests, so it has
//     nothing to answer; it is dropped.
//
// A message that is not JSON-RPC 2.0 is answered with a JSON-RPC error
// response: code -32700 for invalid JSON, -32600 otherwise, both with a
// null ID. A request whose ID is already pending is answered with a -32600
// error, without reaching the server. The server's own errors come back as
// the SDK encodes them: a JSON-RPC error for an unknown method or invalid
// params, a tool result with isError set for a tool that fails.
//
// HandleMCP returns a Go error only when it has no response: [ErrClosed]
// once the session is closed (also for a request whose connection closed
// before the server answered it), ctx's error, or the SDK's error when a
// new initialize request cannot connect.
//
// The server's handlers run with the values of the context that connected
// the session: the one given to NewSession, or ctx of the HandleMCP call
// that carried a later initialize request (see [Session]); not those of
// each request's ctx.
func (s *Session) HandleMCP(ctx context.Context, message json.RawMessage) (json.RawMessage, error) {
	msg, err := jsonrpc.DecodeMessage(message)
	if err != nil {
		code := jsonrpc.CodeInvalidRequest
		if !json.Valid(message) {
			code = jsonrpc.CodeParseError
		}
		return errorResponse(jsonrpc.ID{}, code, "mcpbridge: "+err.Error()), nil
	}
	switch m := msg.(type) {
	case *jsonrpc.Request:
		c, err := s.conn(ctx, m.IsCall() && m.Method == methodInitialize)
		if err != nil {
			return nil, err
		}
		if !m.IsCall() {
			c.push(m)
			return nil, nil
		}
		return c.call(ctx, m)
	case *jsonrpc.Response:
		s.bridge.log.DebugContext(ctx, "mcpbridge: dropped a response from the client", "id", m.ID.Raw())
	}
	return nil, nil
}

// conn returns the current connection. For an initialize request it
// starts a new one if the current connection already had one.
func (s *Session) conn(ctx context.Context, initialize bool) (*conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	c := s.cur
	if !initialize {
		return c, nil
	}
	if c.initialized {
		next, err := s.connect(ctx)
		if err != nil {
			return nil, err
		}
		old := c
		s.retiring.Go(func() { _ = old.shutdown() })
		s.cur, c = next, next
	}
	c.initialized = true
	return c, nil
}

// Close closes the session: it cancels the contexts of the server's
// running handlers, waits for them to return, and disconnects from the
// server. Requests still waiting in HandleMCP return [ErrClosed], and so
// do later calls of HandleMCP. A handler that ignores its context's
// cancellation keeps Close waiting. Close returns the SDK's error from
// closing the connection, usually nil; later calls return the same.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		c := s.cur
		s.mu.Unlock()
		s.closeErr = c.shutdown()
		s.retiring.Wait()
	})
	return s.closeErr
}

// errorResponse returns a JSON-RPC error response. An invalid id is
// written as null.
func errorResponse(id jsonrpc.ID, code int, message string) json.RawMessage {
	data, _ := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      any    `json:"id"`
		Error   any    `json:"error"`
	}{"2.0", id.Raw(), &jsonrpc.Error{Code: int64(code), Message: message}})
	return data
}
