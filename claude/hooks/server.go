package hooks

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
)

// MCPSendFunc sends a JSON-RPC message from an in-process MCP server to
// Claude Code.
type MCPSendFunc = func(ctx context.Context, message json.RawMessage) error

// MCPSessionHandler handles the JSON-RPC messages of one MCP connection.
// It returns the response, or nil for notifications.
type MCPSessionHandler = interface {
	HandleMCP(ctx context.Context, message json.RawMessage) (json.RawMessage, error)
}

// MCPSessionFactory creates the handler for one MCP connection. It has the
// shape of claude/headless's factory and is satisfied by an mcpbridge
// bridge, so `mcpbridge.New(server)` plugs in without adapters. send
// delivers server-initiated messages (notifications) to Claude. When the
// connection ends the handler is closed if it implements [io.Closer].
type MCPSessionFactory interface {
	NewMCPSession(ctx context.Context, send MCPSendFunc) (MCPSessionHandler, error)
}

// StatusFunc renders the status line for session from a sanitized
// snapshot. The returned text is printed by the status line command.
type StatusFunc func(ctx context.Context, session string, s StatusSnapshot) string

// Server is the supervising side: it accepts connections from the
// commands Claude Code runs (hooks, status line, MCP relay), checks their
// token and dispatches to the registered callbacks.
//
// Register handlers before Serve. The zero Server is ready to use. All
// methods are safe for concurrent use.
type Server struct {
	// Logger receives connection-level problems; nil keeps the server
	// silent.
	Logger *slog.Logger
	// Network and Address are what children dial, for example "unix" and
	// a socket path. When empty they are taken from the listener passed to
	// Serve.
	Network, Address string

	mu       sync.Mutex
	sessions map[string]string // session -> token
	hooks    map[HookEvent]HookFunc
	status   StatusFunc
	mcp      map[string]MCPSessionFactory
	conns    map[net.Conn]struct{}
}

// OnHook sets the function that handles event for every session,
// replacing an earlier one; a nil fn removes it. Events without a function
// answer with an empty output, which lets Claude continue.
func (s *Server) OnHook(event HookEvent, fn HookFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn == nil {
		delete(s.hooks, event)
		return
	}
	if s.hooks == nil {
		s.hooks = map[HookEvent]HookFunc{}
	}
	s.hooks[event] = fn
}

// OnStatusLine sets the status line renderer; nil removes it.
func (s *Server) OnStatusLine(fn StatusFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = fn
}

// OnMCP serves the MCP server name through f; a nil f removes it. Claude
// sees its tools as "mcp__<name>__<tool>".
func (s *Server) OnMCP(name string, f MCPSessionFactory) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f == nil {
		delete(s.mcp, name)
		return
	}
	if s.mcp == nil {
		s.mcp = map[string]MCPSessionFactory{}
	}
	s.mcp[name] = f
}

// Register admits session and returns its credentials. It returns an
// error wrapping [ErrSession] for an empty or already registered name.
func (s *Server) Register(session string) (Registration, error) {
	if session == "" {
		return Registration{}, fmt.Errorf("%w: empty name", ErrSession)
	}
	var tok [32]byte
	if _, err := rand.Read(tok[:]); err != nil {
		return Registration{}, fmt.Errorf("hooks: token: %w", err)
	}
	token := hex.EncodeToString(tok[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, dup := s.sessions[session]; dup {
		return Registration{}, fmt.Errorf("%w: %q already registered", ErrSession, session)
	}
	if s.sessions == nil {
		s.sessions = map[string]string{}
	}
	s.sessions[session] = token
	return Registration{Session: session, Token: token, server: s}, nil
}

// Unregister revokes session's token; later connections with it are
// refused. Unknown sessions are ignored.
func (s *Server) Unregister(session string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, session)
}

// sessionFor returns the session owning token, in constant time per
// session.
func (s *Server) sessionFor(token string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	found, name := 0, ""
	for session, t := range s.sessions {
		if subtle.ConstantTimeCompare([]byte(t), []byte(token)) == 1 {
			found, name = 1, session
		}
	}
	return name, found == 1
}

func (s *Server) logf(msg string, args ...any) {
	if s.Logger != nil {
		s.Logger.Warn(msg, args...)
	}
}

// Serve accepts connections on l until ctx ends or l fails, then closes l
// and every open connection and waits for the handlers. It returns nil
// when ctx ended, else the accept error.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	s.mu.Lock()
	if s.Network == "" && s.Address == "" {
		s.Network, s.Address = l.Addr().Network(), l.Addr().String()
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer func() {
		stop()
		_ = l.Close()
		s.closeConns()
		wg.Wait()
	}()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("hooks: accept: %w", err)
		}
		wg.Go(func() { s.ServeConn(ctx, c) })
	}
}

func (s *Server) closeConns() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		_ = c.Close()
	}
}

// ServeConn serves one connection and closes it. It is what Serve runs per
// accepted connection; call it directly to serve a connection obtained
// another way, such as one end of a net.Pipe.
func (s *Server) ServeConn(ctx context.Context, c net.Conn) {
	s.mu.Lock()
	if s.conns == nil {
		s.conns = map[net.Conn]struct{}{}
	}
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		_ = c.Close()
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
	}()

	r := bufio.NewReader(c)
	line, err := readLine(r)
	if err != nil {
		return
	}
	var req request
	if err := json.Unmarshal(line, &req); err != nil {
		_ = writeLine(c, response{Error: "malformed request"})
		return
	}
	session, ok := s.sessionFor(req.Token)
	if !ok {
		_ = writeLine(c, response{Code: codeUnauthorized, Error: "unauthorized"})
		return
	}
	switch req.Kind {
	case kindHook:
		_ = writeLine(c, s.handleHook(ctx, session, req.Payload))
	case kindStatus:
		_ = writeLine(c, s.handleStatus(ctx, session, req.Payload))
	case kindMCP:
		s.handleMCP(ctx, session, req.Name, c, r)
	default:
		_ = writeLine(c, response{Error: fmt.Sprintf("unknown kind %q", req.Kind)})
	}
}

// handleHook runs the function for the payload's event. A failing
// PermissionRequest function becomes a deny.
func (s *Server) handleHook(ctx context.Context, session string, payload json.RawMessage) response {
	in, err := ParseHookInput(payload)
	if err != nil {
		return response{Error: err.Error()}
	}
	s.mu.Lock()
	fn := s.hooks[in.Event]
	s.mu.Unlock()
	if fn == nil {
		return response{OK: true}
	}
	out, err := callHook(ctx, fn, session, in)
	if err != nil {
		s.logf("hook failed", "event", string(in.Event), "session", session, "error", err)
		if in.Event == HookPermissionRequest {
			out = DenyPermission("permission hook failed")
		} else {
			return response{Error: "hook failed"}
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return response{Error: "encode output"}
	}
	return response{OK: true, Output: b}
}

// errPanic wraps a recovered panic of a hook function.
var errPanic = errors.New("hooks: hook panicked")

// callHook calls fn and turns a panic into an error.
func callHook(ctx context.Context, fn HookFunc, session string, in HookInput) (out HookOutput, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", errPanic, r)
		}
	}()
	return fn(ctx, session, in)
}

func (s *Server) handleStatus(ctx context.Context, session string, payload json.RawMessage) response {
	s.mu.Lock()
	fn := s.status
	s.mu.Unlock()
	snap, ok := SanitizeStatus(payload)
	if fn == nil || !ok {
		return response{OK: true}
	}
	return response{OK: true, Text: fn(ctx, session, snap)}
}

// handleMCP relays JSON-RPC lines between c and a session handler.
func (s *Server) handleMCP(ctx context.Context, session, name string, c net.Conn, r *bufio.Reader) {
	s.mu.Lock()
	f := s.mcp[name]
	s.mu.Unlock()
	if f == nil {
		_ = writeLine(c, response{Error: fmt.Sprintf("no MCP server %q", name)})
		return
	}
	var wmu sync.Mutex
	write := func(b []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return writeRaw(c, b)
	}
	send := func(_ context.Context, m json.RawMessage) error { return write(m) }
	h, err := f.NewMCPSession(ctx, send)
	if err != nil || h == nil {
		s.logf("mcp session failed", "server", name, "session", session, "error", err)
		_ = writeLine(c, response{Error: "mcp session failed"})
		return
	}
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		if cl, ok := h.(io.Closer); ok {
			_ = cl.Close()
		}
	}()
	if writeLine(c, response{OK: true}) != nil {
		return
	}
	for {
		line, err := readLine(r)
		if err != nil {
			return
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		msg := json.RawMessage(line)
		wg.Go(func() {
			resp, err := h.HandleMCP(ctx, msg)
			if err != nil {
				resp = rpcError(msg, err)
			}
			if len(resp) > 0 {
				_ = write(resp)
			}
		})
	}
}

// rpcError answers msg with a JSON-RPC internal error; nil for a
// notification.
func rpcError(msg json.RawMessage, cause error) json.RawMessage {
	var m struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(msg, &m) != nil || len(m.ID) == 0 {
		return nil
	}
	b, _ := json.Marshal(map[string]any{ //nolint:errchkjson // plain values
		"jsonrpc": "2.0",
		"id":      m.ID,
		"error":   map[string]any{"code": -32603, "message": cause.Error()},
	})
	return b
}
