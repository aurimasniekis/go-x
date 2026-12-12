package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"sync"
)

// MCPHandler serves an in-process ("sdk") MCP server: it receives each
// JSON-RPC message the CLI sends to the server and returns the JSON-RPC
// response, or nil for notifications. It is called in its own goroutine
// per message; ctx is canceled when the CLI withdraws the request or the
// session ends. A returned error is answered with a JSON-RPC error.
//
// One MCPHandler given to [WithSDKMCPServer] serves every session that the
// option applies to, with no way to tell them apart. A handler that keeps
// per-connection state, such as an MCP server that needs its own
// initialize handshake per client, implements [MCPSessionFactory] too.
type MCPHandler interface {
	HandleMCP(ctx context.Context, message json.RawMessage) (json.RawMessage, error)
}

// MCPHandlerFunc adapts a function to [MCPHandler].
type MCPHandlerFunc func(ctx context.Context, message json.RawMessage) (json.RawMessage, error)

// HandleMCP calls f.
func (f MCPHandlerFunc) HandleMCP(ctx context.Context, message json.RawMessage) (json.RawMessage, error) {
	return f(ctx, message)
}

// MCPSessionFactory is implemented by an [MCPHandler] that wants a handler
// of its own for each session. When the handler given to
// [WithSDKMCPServer] implements it, every [Session] calls NewMCPSession
// on the first mcp_message the CLI sends to that server, and routes the
// server's messages to the returned handler instead of the
// shared one; the shared HandleMCP is not called. When the session ends,
// after every callback has returned, the per-session handler is closed if
// it implements [io.Closer].
//
// ctx is the context of the message that caused the call: it bounds the
// creation only, not the handler's life. send delivers a JSON-RPC message
// from the server to the CLI (a notification such as logging, progress or
// list changes) as an mcp_message control request, and waits for the CLI
// to acknowledge it. It returns [ErrClosed] once the session's input is
// closed or the session has ended, a [*ControlError] when the CLI refuses
// the message, or ctx's error. send is safe for concurrent use. Whatever
// the CLI sends back for the server arrives through HandleMCP like any
// other message.
//
// A NewMCPSession error is answered with a JSON-RPC error to the message
// that caused the call, and the next message for the server tries again.
//
// The method's parameter and result types are aliases of unnamed types
// ([MCPSendFunc], [MCPSessionHandler]), so a package can implement this
// interface without importing headless.
type MCPSessionFactory interface {
	NewMCPSession(ctx context.Context, send MCPSendFunc) (MCPSessionHandler, error)
}

// MCPSendFunc sends a JSON-RPC message from an in-process MCP server to
// the CLI; see [MCPSessionFactory].
type MCPSendFunc = func(ctx context.Context, message json.RawMessage) error

// MCPSessionHandler is the per-session handler that
// [MCPSessionFactory.NewMCPSession] returns: the method set of
// [MCPHandler] as an unnamed interface type.
type MCPSessionHandler = interface {
	HandleMCP(ctx context.Context, message json.RawMessage) (json.RawMessage, error)
}

// WithSDKMCPServer serves the MCP server name in this process with h: it
// is declared to the CLI as {"type":"sdk","name":name} in --mcp-config,
// and its JSON-RPC traffic travels over the control protocol. Its tools
// appear to Claude as "mcp__<name>__<tool>". Repeated calls add servers.
// When h implements [MCPSessionFactory], each session gets a handler of
// its own.
func WithSDKMCPServer(name string, h MCPHandler) Option {
	return func(c *config) {
		if name == "" || h == nil {
			c.invalid("SDK MCP server needs a name and a handler")
			return
		}
		if c.sdkServers == nil {
			c.sdkServers = map[string]MCPHandler{}
		}
		c.sdkServers[name] = h
	}
}

// sdkServerConfigs returns the --mcp-config entries of SDK servers.
func (c *config) sdkServerConfigs() map[string]any {
	out := map[string]any{}
	for name := range maps.Keys(c.sdkServers) {
		out[name] = map[string]string{"type": "sdk", "name": name}
	}
	return out
}

// errNoMCPHandler reports a factory that returned neither a handler nor
// an error.
var errNoMCPHandler = errors.New("no handler")

// mcpSessions holds a session's handlers from [MCPSessionFactory].
type mcpSessions struct {
	mu       sync.Mutex // held while a factory runs, so each server gets one handler
	handlers map[string]MCPSessionHandler
	closed   bool
}

// mcpHandler returns the handler for the SDK server name, creating the
// session's own when the configured one is an MCPSessionFactory. It
// reports false when there is no such server.
func (s *Session) mcpHandler(ctx context.Context, name string) (MCPSessionHandler, bool, error) {
	h, ok := s.cfg.sdkServers[name]
	if !ok {
		return nil, false, nil
	}
	f, ok := h.(MCPSessionFactory)
	if !ok {
		return h, true, nil
	}
	m := &s.mcp
	m.mu.Lock()
	defer m.mu.Unlock()
	if sh, ok := m.handlers[name]; ok {
		return sh, true, nil
	}
	if m.closed {
		return nil, true, ErrClosed
	}
	send := func(ctx context.Context, message json.RawMessage) error {
		_, err := s.control(ctx, "mcp_message", map[string]any{"server_name": name, "message": message})
		return err
	}
	sh, err := f.NewMCPSession(ctx, send)
	if err == nil && sh == nil {
		err = errNoMCPHandler
	}
	if err != nil {
		return nil, true, fmt.Errorf("headless: MCP session for server %q: %w", name, err)
	}
	if m.handlers == nil {
		m.handlers = map[string]MCPSessionHandler{}
	}
	m.handlers[name] = sh
	return sh, true, nil
}

// closeMCP closes the session's own MCP handlers that are io.Closers. It
// runs once no callback is running.
func (s *Session) closeMCP() {
	m := &s.mcp
	m.mu.Lock()
	m.closed = true
	handlers := m.handlers
	m.handlers = nil
	m.mu.Unlock()
	for name, h := range handlers {
		if c, ok := h.(io.Closer); ok {
			if err := c.Close(); err != nil {
				s.log.Debug("headless: close MCP session", "server", name, "error", err)
			}
		}
	}
}

// answerMCP handles an mcp_message request.
func (s *Session) answerMCP(ctx context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		ServerName string          `json:"server_name"`
		Message    json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, fmt.Errorf("headless: mcp_message request: %w", err)
	}
	var head struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(req.Message, &head)
	rpcError := func(code int, msg string) json.RawMessage {
		id := head.ID
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		data, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": id,
			"error": map[string]any{"code": code, "message": msg},
		})
		return data
	}
	var resp json.RawMessage
	h, found, err := s.mcpHandler(ctx, req.ServerName)
	switch {
	case !found:
		resp = rpcError(-32601, "Server '"+req.ServerName+"' not found")
	case err != nil:
		resp = rpcError(-32603, err.Error())
	default:
		if out, err := h.HandleMCP(ctx, req.Message); err != nil {
			resp = rpcError(-32603, err.Error())
		} else {
			resp = out
		}
	}
	if len(resp) == 0 {
		resp = json.RawMessage(`{"jsonrpc":"2.0","result":{}}`)
	}
	return map[string]any{"mcp_response": resp}, nil
}
